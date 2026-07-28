// Package arw2uhdr converts a Sony ARW + camera JPEG pair into an Ultra HDR
// (JPEG_R) image: the camera JPEG stays byte-for-byte as the SDR base, the RAW
// drives the highlight boost, and a gain map makes highlights pop on HDR displays
// while SDR viewers see the untouched JPEG.
//
// By default the RAW is lens-corrected with Sony's embedded distortion/CA profile
// and registered onto the JPEG grid, then [HDRRaw] takes the per-pixel boost from
// how much brighter the RAW is than the JPEG, gated by JPEG luma so highlights
// lift while shadows stay put — clipped regions come back as real RAW detail.
// [HDRHighlight] and [HDRDevelop] select the two alternative renditions.
//
// # The pipeline
//
// A conversion is a chain of swappable stages — [RawDecoder], [LensCorrector],
// [Registrar], [BaseFixer], [HDRRenderer] and [UltraHDREncoder]. [New] wires the default
// LibRaw + pure-Go implementations from [Options]; replace any field on the returned
// [Converter] to plug in custom behaviour (e.g. a different raw handler or Ultra HDR
// backend). [Registrar] and [BaseFixer] are optional: a nil one means that step does not
// happen, which is the only switch for it.
//
// Facts that are only knowable per frame — the raw's linearity limit, the base JPEG's
// colour space — reach the stages through a [Scene] rather than through [Options], via the
// optional [SceneRegistrar], [SceneBaseFixer], [SceneRenderer] and [SceneEncoder]
// interfaces, listed here in the order the pipeline consults them.
//
// # Concurrency
//
// A [Converter] is safe for concurrent use by multiple goroutines, and this is a supported
// way to use it rather than an accident: [Converter.Convert] holds no per-conversion state
// on the receiver, the default stages are immutable value types, and the per-frame
// specialisation the optional interfaces perform returns a copy instead of mutating the
// stage. Measured under review finding A11: eight parallel conversions of the same pair
// produce identical output and run clean under -race. Custom stages must hold up their end
// — Convert may call one from several goroutines at once.
//
// What is *not* safe is mutating the Converter's own fields while a conversion is running.
// Configure it, then use it.
package arw2uhdr

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg" // the base is a JPEG; registering the decoder is the point
	"io"
	"io/fs"
	"log/slog"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/invis/arw2uhdr/internal/basefix"
	"github.com/invis/arw2uhdr/internal/color"
	"github.com/invis/arw2uhdr/internal/icc"
	"github.com/invis/arw2uhdr/internal/imaging"
)

// Input names the files for one conversion.
type Input struct {
	ARW    string // source raw
	JPEG   string // full-resolution camera JPEG (the SDR base)
	Output string // destination Ultra HDR path
}

// Streams is [Input] for a caller that has readers and a writer rather than paths, e.g. an
// HTTP handler or an archive walker. [Converter.ConvertStreams] consumes it.
//
// ARW is spilled to a temporary file before decoding. That is not laziness: LibRaw's
// reader and the Sony lens-profile reader are both path-based, and a raw is opened twice
// during a conversion, so a reader would have to be buffered in full either way — 20-40 MB
// on disk instead of in the heap, next to a pipeline that already peaks well above a
// gigabyte. Set [Streams.Name] to keep the temporary's name recognisable in an error.
type Streams struct {
	ARW    io.Reader
	JPEG   io.Reader
	Output io.Writer
	Name   string // optional label used in the temporary file's name and in [Result.Output]
}

// Result reports what a conversion did.
type Result struct {
	Output          string  `json:"output"`
	Width           int     `json:"width"`
	Height          int     `json:"height"`
	Model           string  `json:"model"`
	Registered      bool    `json:"registered"`
	RegistrationSx  float64 `json:"registration_sx"`
	RegistrationSy  float64 `json:"registration_sy"`
	GainMapChannels int     `json:"gainmap_channels"`
	MaxBoostStops   float64 `json:"max_boost_stops"`
	OutputBytes     int     `json:"output_bytes"`
	ElapsedMs       int64   `json:"elapsed_ms"`

	// RegistrationOxFrac and RegistrationOyFrac complete the affine the registrar fitted:
	// the residual translation, as a fraction of width and height. Sx/Sy alone never
	// described the alignment.
	RegistrationOxFrac float64 `json:"registration_ox_frac"`
	RegistrationOyFrac float64 `json:"registration_oy_frac"`

	// BaseSpace is the colour space the base JPEG was taken to be in, after
	// [Options.SourceSpace] and the file's own evidence were reconciled. It is reported
	// because "the file did not say and sRGB was assumed" is a decision the output depends
	// on, and it used to be made silently.
	BaseSpace ColorSpace `json:"base_space"`

	// Render is what the HDR build measured, when the renderer offered it
	// ([StatsRenderer]). MaxBoostStops above is the *encoded* peak; this one is the peak
	// actually applied, which is the number that says whether [Options.MaxBoost] bound.
	Render *RenderStats `json:"render,omitempty"`

	// BaseFix is what [Options.BaseFix] did, or nil when the base passed through
	// untouched.
	BaseFix *BaseFixStats `json:"basefix,omitempty"`

	// GainMap is the encoded map and its metadata, when the encoder returned it. It is
	// excluded from the JSON form deliberately: at [Options.GainMapScale] 1 the pixels are
	// tens of megabytes and nobody wants them base64'd into a log line.
	GainMap *GainMap `json:"-"`
}

// Converter composes the pipeline stages. Construct it with [New] and, optionally,
// override any stage before calling [Converter.Convert]. See the package doc on
// concurrency: a configured Converter may be used from many goroutines at once.
type Converter struct {
	Decoder   RawDecoder
	Corrector LensCorrector

	// Registrar aligns the decoded raw to the JPEG's grid. nil means no registration, and
	// it is the only switch for it: [New] leaves this nil when [Options.Register] is
	// false, so there is no second boolean to disagree with the field.
	Registrar Registrar

	// BaseFixer reconstructs clipped highlights in the base JPEG. nil — the default —
	// means the camera JPEG is passed through byte-for-byte, which is this tool's whole
	// premise. See [Options.BaseFix] for the trade turning it on makes.
	BaseFixer BaseFixer

	Renderer HDRRenderer
	Encoder  UltraHDREncoder

	// SourceSpace overrides what colour space the base JPEG's pixels are taken to be in.
	// [SpaceAuto], the zero value, means identify it from the file. This is a property of
	// the conversion rather than of any one stage — it decides how the base is linearized
	// before any stage sees it — which is why it lives here and not behind an interface.
	SourceSpace ColorSpace

	// Log receives structured progress at Debug level; nil discards. It is the pipeline's
	// logger and, through [Scene.Log], the one the default stages adopt per frame, so
	// changing it after [New] takes effect everywhere rather than only in Convert's own
	// lines.
	Log *slog.Logger

	// optsErr is what [Options.Validate] said about the Options [New] was given, held until
	// [Converter.Convert] can return it. A Converter assembled literally has no Options and
	// so no error to hold.
	optsErr error
}

// ErrNoStage reports a [Converter] used before its stages were set — most often the zero
// value, which used to panic with a nil-pointer dereference several seconds into a
// conversion (review finding A10).
var ErrNoStage = errors.New("arw2uhdr: pipeline stage not set")

// New builds a Converter with the default stages configured from o.
//
// o is validated. New cannot return the error — its result is passed directly into other
// calls at existing call sites, and widening it to two values would break every one of them
// for a condition none of them can currently produce — so it holds the error and
// [Converter.Convert] returns it before reading any input. Nothing is silently accepted: an
// invalid Options converts nothing. New(Options{}) is invalid, because the zero value sets
// MaxBoost and GainMapScale to 0.
//
// A caller that wants the diagnosis before building anything calls [Options.Validate]
// itself; that is the eager form, and there is no second constructor for it.
func New(o Options) *Converter {
	c := &Converter{
		Decoder:     NewLibRawDecoder(o),
		Corrector:   NewEmbeddedLensCorrector(o),
		Renderer:    NewRawBoostRenderer(o),
		Encoder:     NewGoEncoder(o),
		SourceSpace: o.SourceSpace,
		Log:         o.logger(),
		optsErr:     o.Validate(),
	}
	// An off switch is expressed by the absence of the stage, not by a flag beside it.
	if o.Register {
		c.Registrar = NewAffineRegistrar(o)
	}
	if o.BaseFix {
		c.BaseFixer = NewHighlightBaseFixer(o)
	}
	return c
}

// Convert is a one-shot convenience: New(o).Convert(ctx, in).
func Convert(ctx context.Context, in Input, o Options) (*Result, error) {
	return New(o).Convert(ctx, in)
}

// Convert runs the pipeline for one input pair and writes in.Output. ctx is honoured at
// every stage boundary and inside the two longest stages, so a cancelled conversion neither
// finishes nor leaves a file behind.
//
// If the [Options] given to [New] did not validate, Convert returns that error — an
// [errors.Join] of every problem, each wrapping [ErrInvalidOptions] — and does no work. A
// Converter missing a stage returns [ErrNoStage] the same way.
func (c *Converter) Convert(ctx context.Context, in Input) (*Result, error) {
	if err := c.ready(); err != nil {
		return nil, err
	}
	base, err := os.ReadFile(in.JPEG)
	if err != nil {
		return nil, stageErr(StageInput, err)
	}
	res, data, err := c.run(ctx, in.ARW, base)
	if err != nil {
		return nil, err
	}
	// The encode is the longest single step, and a stage that only checks ctx on entry
	// reports success for work the caller cancelled part-way through. Convert then wrote the
	// file and returned a nil error: review finding A5 measured a 10,642,129-byte output
	// left behind by a conversion the caller had cancelled. Re-check before committing
	// anything to disk, and report the cancellation instead of the result.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := writeFileAtomic(in.Output, data, 0o644); err != nil {
		return nil, stageErr(StageWrite, err)
	}
	res.Output = in.Output
	return res, nil
}

// ConvertStreams runs the pipeline over readers and writes the finished file to
// s.Output. It is [Converter.Convert] for a caller whose inputs are not files.
//
// s.ARW is copied to a temporary file first — see [Streams] for why — and removed before
// this returns, whatever happened. The output is written in one Write after the conversion
// has succeeded and after a last cancellation check, so a cancelled conversion writes
// nothing at all; note that unlike Convert, which renames a complete file into place, this
// cannot make a partial write to somebody else's io.Writer impossible.
func (c *Converter) ConvertStreams(ctx context.Context, s Streams) (*Result, error) {
	if err := c.ready(); err != nil {
		return nil, err
	}
	if s.ARW == nil || s.JPEG == nil || s.Output == nil {
		return nil, stageErr(StageInput, errors.New("ConvertStreams: ARW, JPEG and Output are all required"))
	}
	base, err := io.ReadAll(s.JPEG)
	if err != nil {
		return nil, stageErr(StageInput, fmt.Errorf("reading base JPEG: %w", err))
	}
	name := s.Name
	if name == "" {
		name = "stream"
	}
	arwPath, cleanup, err := spillToFile(s.ARW, name)
	if err != nil {
		return nil, stageErr(StageInput, err)
	}
	defer cleanup()

	res, data, err := c.run(ctx, arwPath, base)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, err := s.Output.Write(data); err != nil {
		return nil, stageErr(StageWrite, err)
	}
	res.Output = s.Name
	return res, nil
}

// ready reports every stage the Converter is missing at once, plus whatever
// [Options.Validate] said, so a caller sees the whole problem rather than the first field
// the pipeline happened to dereference.
func (c *Converter) ready() error {
	if c.optsErr != nil {
		return c.optsErr
	}
	var probs []error
	miss := func(name string) { probs = append(probs, fmt.Errorf("%w: %s", ErrNoStage, name)) }
	if c.Decoder == nil {
		miss("Decoder")
	}
	if c.Corrector == nil {
		miss("Corrector")
	}
	if c.Renderer == nil {
		miss("Renderer")
	}
	if c.Encoder == nil {
		miss("Encoder")
	}
	return errors.Join(probs...)
}

// logger is the pipeline's logger, tolerating a Converter built without one.
func (c *Converter) logger() *slog.Logger {
	if c.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return c.Log
}

// run is the pipeline itself, independent of where the bytes came from and where they are
// going. It returns the finished file rather than writing it, so both entry points can do
// their own last cancellation check before anything is committed.
//
// The order of the steps is also a memory plan. A 5472x3648 float32 RGB image is 228 MiB,
// and the conversion used to hold six of them at once (review finding C2): the base JPEG's
// encoded pixels stayed reachable to the end because Result read its dimensions there, and
// the decoded raw stayed reachable beside its own resized copy. Here each one's last use is
// brought as early as it can go, so the garbage collector can drop it.
func (c *Converter) run(ctx context.Context, arwPath string, baseJPEG []byte) (*Result, []byte, error) {
	t0 := time.Now()
	log := c.logger()
	res := &Result{}

	rawImg, meta, err := c.Decoder.Decode(ctx, arwPath)
	if err != nil {
		return nil, nil, stageErr(StageDecode, err)
	}
	if meta == nil {
		meta = &RawMeta{}
	}
	if err := validateStage(StageDecode, "decoded image", rawImg); err != nil {
		return nil, nil, err
	}
	log.Debug("decoded", "w", meta.Width, "h", meta.Height, "model", meta.Model,
		"linear_limit", meta.LinearLimit, "inset_crop", meta.InsetCropApplied)
	res.Model = meta.Model

	rawImg, err = c.Corrector.Correct(ctx, rawImg, arwPath)
	if err != nil {
		return nil, nil, stageErr(StageLens, err)
	}
	if err := validateStage(StageLens, "corrected image", rawImg); err != nil {
		return nil, nil, err
	}

	jpg, err := decodeBaseJPEG(baseJPEG)
	if err != nil {
		return nil, nil, stageErr(StageInput, err)
	}
	if err := validateStage(StageInput, "base JPEG", jpg); err != nil {
		return nil, nil, err
	}
	// Read the dimensions once, here. Result used to take them from jpg after the encode,
	// which kept 228 MiB of already-dead pixels reachable across the two longest stages.
	res.Width, res.Height = jpg.W, jpg.H

	id := icc.IdentifyJPEG(baseJPEG)
	space := resolveSpace(c.SourceSpace, id.Space, id.String(), log)
	res.BaseSpace = space
	scene := Scene{Raw: meta, BaseSpace: space, BaseWidth: jpg.W, BaseHeight: jpg.H, Log: log}

	// Registration and the resize below are the expensive steps — registration alone was
	// 46% of wall clock and 66% of allocation when the pipeline was profiled. Every stage
	// opens with this check; without it here, cancelling still paid for a full resize and
	// estimate first.
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	rawAligned := rawImg
	if rawImg.W != jpg.W || rawImg.H != jpg.H {
		// Only when it is actually needed. Since the decoder started honouring the vendor
		// inset crop, every one of this project's samples decodes to exactly the JPEG's
		// 5472x3648, where this resize is a bit-exact identity: measured 0 of 59,885,568
		// float32 samples changed on all seven, at the cost of a 228 MiB allocation and a
		// full bilinear pass. A raw that does not match still gets resampled.
		log.Debug("resizing raw to the JPEG grid", "from_w", rawImg.W, "from_h", rawImg.H,
			"to_w", jpg.W, "to_h", jpg.H)
		rawAligned = rawImg.Resize(jpg.W, jpg.H)
	}

	// Start from the identity so that a nil Registrar reports a scale of 1 rather than a
	// scale of 0, which would read as "the raw was collapsed to a point" instead of
	// "nothing was done"; identityRegistration is the one place that says what that is.
	rg := identityRegistration()
	if c.Registrar != nil {
		reg := c.Registrar
		if sr, ok := reg.(SceneRegistrar); ok {
			reg = sr.ForScene(scene)
		}
		out, r, err := reg.Register(ctx, jpg, rawAligned)
		if err != nil {
			return nil, nil, stageErr(StageRegister, err)
		}
		if err := validateStage(StageRegister, "registered image", out); err != nil {
			return nil, nil, err
		}
		rawAligned, rg = out, r
	}
	res.Registered = rg.Applied
	res.RegistrationSx, res.RegistrationSy = rg.Sx, rg.Sy
	res.RegistrationOxFrac, res.RegistrationOyFrac = rg.OxFrac, rg.OyFrac

	// The base is linearized after registration because the estimator is fitted against the
	// JPEG's encoded pixels — see [Registrar] — and doing it here is what lets jpg die
	// immediately afterwards instead of living beside its own linearisation.
	// jpg is not read again after this line, and neither is rawImg after the resize above;
	// the compiler's liveness analysis is what actually frees them, so the release is in
	// the ordering rather than in an assignment a linter would call ineffectual.
	sdrLin := linearizeBase(jpg, space)

	// The raw arrives on BT.709 primaries. If the base is on different ones, move it,
	// because from here every stage treats the two as commensurable. For an sRGB base the
	// matrix is the identity and this is a no-op that allocates nothing.
	rawAligned = toBasePrimaries(rawAligned, space)

	if c.BaseFixer != nil {
		fixer := c.BaseFixer
		if sf, ok := fixer.(SceneBaseFixer); ok {
			fixer = sf.ForScene(scene)
		}
		fix, err := fixer.FixBase(ctx, baseJPEG, sdrLin, rawAligned)
		if err != nil {
			return nil, nil, stageErr(StageBaseFix, err)
		}
		if err := validateStage(StageBaseFix, "repaired base", fix.SDRLinear); err != nil {
			return nil, nil, err
		}
		// Both, together, from one result. THE GAIN MAP MUST BE COMPUTED FROM THE NEW
		// SDRLinear: carrying the new base forward with the old linear image applies the
		// highlight correction twice, by exactly BaseFixStats.ExtraGainStopsMax, and
		// nothing in the output file says it happened. See [Options.BaseFix].
		baseJPEG, sdrLin = fix.JPEG, fix.SDRLinear
		st := fix.Stats
		res.BaseFix = &st
		log.Debug("base highlights repaired", "changed", fix.Stats.Changed,
			"repaired_frac", fix.Stats.RepairedFrac, "extra_gain_stops_max", fix.Stats.ExtraGainStopsMax)
	}

	renderer := c.Renderer
	if sr, ok := renderer.(SceneRenderer); ok {
		renderer = sr.ForScene(scene)
	}
	var hdr *Image
	if sr, ok := renderer.(StatsRenderer); ok {
		var st RenderStats
		hdr, st, err = sr.RenderWithStats(ctx, sdrLin, rawAligned)
		if err == nil {
			res.Render = &st
		}
	} else {
		hdr, err = renderer.Render(ctx, sdrLin, rawAligned)
	}
	if err != nil {
		return nil, nil, stageErr(StageRender, err)
	}
	if err := validateStage(StageRender, "rendered image", hdr); err != nil {
		return nil, nil, err
	}
	// rawAligned's last use is the render call above, so it is collectable from here.

	encoder := c.Encoder
	if se, ok := encoder.(SceneEncoder); ok {
		encoder = se.ForScene(scene)
	}
	enc, err := encoder.Encode(ctx, baseJPEG, sdrLin, hdr)
	if err != nil {
		return nil, nil, stageErr(StageEncode, err)
	}
	if enc.Data == nil {
		return nil, nil, stageErr(StageEncode, errors.New("encoder returned no data"))
	}

	res.GainMapChannels = enc.GainMapChannels
	res.MaxBoostStops = enc.MaxBoostStops
	res.GainMap = enc.GainMap
	res.OutputBytes = len(enc.Data)
	res.ElapsedMs = time.Since(t0).Milliseconds()
	log.Debug("done", "bytes", res.OutputBytes, "elapsed_ms", res.ElapsedMs)
	return res, enc.Data, nil
}

// decodeBaseJPEG decodes the base image from the bytes that will be embedded, rather than
// from the path a second time. One read, one decode, and no window in which the file on
// disk could change between the pixels the gain map is fitted against and the bytes the
// output actually carries.
func decodeBaseJPEG(b []byte) (*Image, error) {
	src, _, err := image.Decode(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	return NewImageFromStd(src)
}

// linearizeBase undoes the base's transfer function, leaving the pixels linear on the
// base's own primaries.
//
// It does not move them onto the working space's primaries, and that is the whole point:
// a gain map is applied by a player to the base image in the base image's colour space, so
// the ratio the map encodes has to be measured there too. For an sRGB base this is exactly
// the sRGB decode the pipeline always did, sample for sample.
func linearizeBase(jpg *Image, s ColorSpace) *Image {
	in := jpg.inner()
	sp := color.Space(s)
	out := imaging.New(in.W, in.H)
	imaging.ParallelRows(in.H, func(y0, y1 int) {
		for i := y0 * in.W * 3; i < y1*in.W*3; i++ {
			out.Pix[i] = sp.Decode(in.Pix[i])
		}
	})
	return asImage(out)
}

// toBasePrimaries moves a working-space linear image onto the base's primaries, returning
// the input untouched when the two share them — which is every sRGB base, i.e. everything
// this tool has ever converted. Nothing is allocated in that case.
func toBasePrimaries(img *Image, s ColorSpace) *Image {
	m := color.LinearMatrix(color.WorkingSpace, color.Space(s))
	if m == color.Identity3 {
		return img
	}
	in := img.inner()
	out := imaging.New(in.W, in.H)
	imaging.ParallelRows(in.H, func(y0, y1 int) {
		for i := y0 * in.W * 3; i < y1*in.W*3; i += 3 {
			r, g, b := float64(in.Pix[i]), float64(in.Pix[i+1]), float64(in.Pix[i+2])
			out.Pix[i] = float32(m[0][0]*r + m[0][1]*g + m[0][2]*b)
			out.Pix[i+1] = float32(m[1][0]*r + m[1][1]*g + m[1][2]*b)
			out.Pix[i+2] = float32(m[2][0]*r + m[2][1]*g + m[2][2]*b)
		}
	})
	return asImage(out)
}

// spillToFile writes r to a temporary file and returns its path plus a cleanup that always
// removes it. See [Streams] for why a reader cannot be fed to the decoder directly.
func spillToFile(r io.Reader, name string) (string, func(), error) {
	f, err := os.CreateTemp("", "arw2uhdr-"+filepath.Base(name)+"-*.ARW")
	if err != nil {
		return "", func() {}, err
	}
	path := f.Name()
	cleanup := func() { _ = os.Remove(path) }
	if _, err := io.Copy(f, r); err != nil {
		_ = f.Close()
		cleanup()
		return "", func() {}, fmt.Errorf("buffering raw input: %w", err)
	}
	if err := f.Close(); err != nil {
		cleanup()
		return "", func() {}, err
	}
	return path, cleanup, nil
}

// writeFileAtomic writes data to a temporary file beside path and renames it into place, so
// path is either absent or a complete Ultra HDR file and never a truncated one.
//
// os.WriteFile creates and truncates the destination up front, which makes every failure
// after that point — a cancelled context, ENOSPC part-way through a 13 MB file, a killed
// process — leave a partial JPEG where a reader expects a whole one. --skip-existing then
// treats that stub as done. rename(2) within one directory is atomic on POSIX, and keeping
// the temporary in the destination's own directory is what keeps it a rename rather than a
// cross-device copy.
//
// The temporary is opened with perm rather than chmod'ed afterwards so the caller's umask
// still applies, exactly as it did to os.WriteFile.
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir, base := filepath.Dir(path), filepath.Base(path)
	var f *os.File
	var tmp string
	for attempt := 0; ; attempt++ {
		tmp = filepath.Join(dir, "."+base+".tmp"+strconv.FormatUint(rand.Uint64(), 36))
		var err error
		f, err = os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
		if err == nil {
			break
		}
		if !errors.Is(err, fs.ErrExist) || attempt >= 100 {
			return err
		}
	}
	// From here every exit removes the temporary; clearing tmp marks the successful path,
	// where it has already been renamed away.
	defer func() {
		if tmp != "" {
			_ = os.Remove(tmp)
		}
	}()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	// Without the sync, a crash between rename and writeback can leave the destination
	// present but empty — the one state the rename was supposed to make impossible.
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	tmp = ""
	return nil
}

// BaseFix is what a [BaseFixer] produced: a new base JPEG and the linear image that goes
// with it. They must be carried forward together — see [BaseFixer].
type BaseFix struct {
	// JPEG is the new base image. When nothing changed it is the caller's own slice.
	JPEG []byte
	// SDRLinear is the linearisation of the pixels stored in JPEG, before the codec's own
	// quantisation. THE GAIN MAP MUST BE COMPUTED FROM THIS.
	SDRLinear *Image
	// Stats is the measured account of what was done, on both sides of the trade.
	Stats BaseFixStats
}

// BaseFixStats reports what a [BaseFixer] did, on both sides of the trade it makes.
type BaseFixStats struct {
	// Changed reports whether any stored 8-bit code actually moved. False means the base
	// and the linear image are the inputs, by identity.
	Changed bool `json:"changed"`
	// ClippedFrac is the fraction of the frame with at least one channel clipped, and
	// RepairedFrac the fraction that was both clipped and changed — the headline "how much
	// of the picture did this fix". Measured across this project's seven samples:
	// 0.000%-9.947%.
	ClippedFrac  float64 `json:"clipped_frac"`
	RepairedFrac float64 `json:"repaired_frac"`
	// ReclippedFrac is the fraction of fully-clipped source pixels still at 255 afterwards:
	// scene levels above the shoulder's top, which stay flat.
	ReclippedFrac float64 `json:"reclipped_frac"`
	// UnclippedChangedFrac is the fraction of never-clipped pixels whose code moved, and
	// the two figures beside it say by how much, in 8-bit codes. This is the do-no-harm
	// account, and it is not zero: measured 0.81%-6.21% of never-clipped pixels move, by a
	// mean of 6.4-13.2 codes and at most 22-27.
	UnclippedChangedFrac float64 `json:"unclipped_changed_frac"`
	UnclippedMeanAbs     float64 `json:"unclipped_mean_abs"`
	UnclippedMaxAbs      int     `json:"unclipped_max_abs"`
	// ExtraGainStopsMax and ExtraGainStopsMean are how much darker the new base is where it
	// changed. A gain map recomputed against the new linear image absorbs exactly this —
	// and if it is not recomputed, this is exactly how much the highlights are
	// over-brightened.
	ExtraGainStopsMax  float64 `json:"extra_gain_stops_max"`
	ExtraGainStopsMean float64 `json:"extra_gain_stops_mean"`
	// AvailableStopsP999 is what the RAW actually held inside the fully-clipped regions,
	// in stops above the old white point, before any compression.
	AvailableStopsP999 float64 `json:"available_stops_p999"`
	// DroppedSegments names JPEG metadata not carried across the re-encode, e.g.
	// "APP2/MPF". A caller that cares about a segment should check this rather than assume.
	DroppedSegments []string `json:"dropped_segments,omitempty"`
	// BytesBefore and BytesAfter are the base JPEG's size either side of the re-encode.
	BytesBefore int `json:"bytes_before"`
	BytesAfter  int `json:"bytes_after"`
}

// BaseFixer rewrites the SDR base before the gain map is computed, to give an SDR viewer
// back some of what the camera clipped.
//
// # The gain map MUST be computed from the returned SDRLinear
//
// This is the one way to get this stage badly wrong and it fails silently. A gain map
// encodes HDR/SDR. Changing the base without recomputing the map leaves every stored gain
// describing a division by the old, brighter, clipped base; a player then multiplies the
// new, deliberately darker base by those stale gains and the highlight correction is
// applied twice, by exactly [BaseFixStats.ExtraGainStopsMax] (0.47-0.67 stops on this
// project's samples). Nothing in the output file records that it happened.
//
// [Converter.Convert] takes both halves of [BaseFix] from one value and hands the new pair
// straight to the encoder, so the pipeline cannot mismatch them; a caller wiring this stage
// by hand has to be as careful. TestBaseFixDoubleApplicationIsCaught is the regression that
// would notice.
//
// A nil BaseFixer means the base passes through byte-for-byte, which is what this tool has
// always done and remains the default.
type BaseFixer interface {
	FixBase(ctx context.Context, baseJPEG []byte, sdrLinear, rawLinear *Image) (BaseFix, error)
}

// NewHighlightBaseFixer returns the default base repairer, configured from o. It always
// returns a working stage; [Options.BaseFix] is honoured by [New], which simply leaves
// [Converter.BaseFixer] nil when the option is off.
func NewHighlightBaseFixer(o Options) BaseFixer { return highlightBaseFixer{opts: o.basefixOptions()} }

type highlightBaseFixer struct{ opts basefix.Options }

// ForScene picks up the two per-frame facts this stage cannot get from Options: the base's
// colour space, which it has to decode and re-encode through, and the raw's linearity
// limit, which it reports against.
func (f highlightBaseFixer) ForScene(s Scene) BaseFixer {
	if s.BaseSpace.Valid() {
		f.opts.Space = color.Space(s.BaseSpace)
	}
	if s.Raw != nil {
		f.opts.RawLinearLimit = s.Raw.LinearLimit
	}
	return f
}

func (f highlightBaseFixer) FixBase(ctx context.Context, baseJPEG []byte, sdrLinear, rawLinear *Image) (BaseFix, error) {
	if err := ctx.Err(); err != nil {
		return BaseFix{}, err
	}
	r, err := basefix.Apply(baseJPEG, sdrLinear.inner(), rawLinear.inner(), f.opts)
	if err != nil {
		return BaseFix{}, err
	}
	return BaseFix{
		JPEG:      r.JPEG,
		SDRLinear: asImage(r.SDRLinear),
		Stats: BaseFixStats{
			Changed:              r.Changed,
			ClippedFrac:          r.Stats.ClippedFrac,
			RepairedFrac:         r.Stats.RepairedFrac,
			ReclippedFrac:        r.Stats.ReclippedFrac,
			UnclippedChangedFrac: r.Stats.UnclippedChangedFrac,
			UnclippedMeanAbs:     r.Stats.UnclippedMeanAbs,
			UnclippedMaxAbs:      r.Stats.UnclippedMaxAbs,
			ExtraGainStopsMax:    r.Stats.ExtraGainStopsMax,
			ExtraGainStopsMean:   r.Stats.ExtraGainStopsMean,
			AvailableStopsP999:   r.Stats.AvailableStopsP999,
			DroppedSegments:      r.DroppedSegments,
			BytesBefore:          r.Stats.BytesBefore,
			BytesAfter:           r.Stats.BytesAfter,
		},
	}, nil
}

// SceneBaseFixer is a [BaseFixer] that wants the per-frame facts in a [Scene].
type SceneBaseFixer interface {
	BaseFixer
	ForScene(s Scene) BaseFixer
}

var _ SceneBaseFixer = highlightBaseFixer{}
