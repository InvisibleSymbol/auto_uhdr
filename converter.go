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
// The conversion is a pipeline of four swappable stages — [RawDecoder],
// [LensCorrector], [HDRRenderer] and [UltraHDREncoder]. [New] wires the default
// LibRaw + pure-Go implementations from [Options]; replace any field on the
// returned [Converter] to plug in custom behaviour (e.g. a different raw handler
// or Ultra HDR backend).
package arw2uhdr

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/invis/arw2uhdr/internal/color"
	"github.com/invis/arw2uhdr/internal/imaging"
	"github.com/invis/arw2uhdr/internal/register"
)

// Input names the files for one conversion.
type Input struct {
	ARW    string // source raw
	JPEG   string // full-resolution camera JPEG (the SDR base)
	Output string // destination Ultra HDR path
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
}

// Converter composes the four pipeline stages. Construct it with [New] and,
// optionally, override any stage before calling [Converter.Convert].
type Converter struct {
	Decoder   RawDecoder
	Corrector LensCorrector
	Renderer  HDRRenderer
	Encoder   UltraHDREncoder

	Register bool // residual registration of the RAW to the JPEG grid
	Log      *slog.Logger

	// optsErr is what [Options.Validate] said about the Options [New] was given, held until
	// [Converter.Convert] can return it. A Converter assembled literally has no Options and
	// so no error to hold.
	optsErr error
}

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
	return &Converter{
		Decoder:   NewLibRawDecoder(o),
		Corrector: NewEmbeddedLensCorrector(o),
		Renderer:  NewRawBoostRenderer(o),
		Encoder:   NewGoEncoder(o),
		Register:  o.Register,
		Log:       o.logger(),
		optsErr:   o.Validate(),
	}
}

// Convert is a one-shot convenience: New(o).Convert(ctx, in).
func Convert(ctx context.Context, in Input, o Options) (*Result, error) {
	return New(o).Convert(ctx, in)
}

// Convert runs the pipeline for one input pair and writes in.Output. ctx is
// honoured at every stage boundary.
//
// If the [Options] given to [New] did not validate, Convert returns that error — an
// [errors.Join] of every problem, each wrapping [ErrInvalidOptions] — and does no work.
func (c *Converter) Convert(ctx context.Context, in Input) (*Result, error) {
	if c.optsErr != nil {
		return nil, c.optsErr
	}
	t0 := time.Now()
	log := c.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}

	img, meta, err := c.Decoder.Decode(ctx, in.ARW)
	if err != nil {
		return nil, stageErr(StageDecode, err)
	}
	log.Debug("decoded", "w", meta.Width, "h", meta.Height, "model", meta.Model)

	img, err = c.Corrector.Correct(ctx, img, in.ARW)
	if err != nil {
		return nil, stageErr(StageLens, err)
	}

	jpg, err := imaging.LoadImage(in.JPEG)
	if err != nil {
		return nil, stageErr(StageInput, err)
	}
	sdrLin := linearizeSRGB(jpg)

	// The two inline steps below are stages in everything but name, and they are the
	// expensive ones — registration alone was 46% of wall clock and 66% of allocation when
	// the pipeline was profiled. Every implemented stage opens with this check; without it
	// here, cancelling during a batch still paid for a full resize and estimate first.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	rawAligned := img.Resize(jpg.W, jpg.H)
	res := &Result{RegistrationSx: 1, RegistrationSy: 1}
	if c.Register {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		aff := register.Estimate(jpg, rawAligned, register.Options{})
		rawAligned = aff.Apply(rawAligned, jpg.W, jpg.H)
		res.Registered = true
		res.RegistrationSx, res.RegistrationSy = aff.Sx, aff.Sy
		log.Debug("registered", "sx", aff.Sx, "sy", aff.Sy)
	}

	hdr, err := c.Renderer.Render(ctx, sdrLin, rawAligned)
	if err != nil {
		return nil, stageErr(StageRender, err)
	}

	base, err := os.ReadFile(in.JPEG)
	if err != nil {
		return nil, stageErr(StageInput, err)
	}
	enc, err := c.Encoder.Encode(ctx, base, sdrLin, hdr)
	if err != nil {
		return nil, stageErr(StageEncode, err)
	}
	// The encode is the longest single step, and a stage that only checks ctx on entry
	// reports success for work the caller cancelled part-way through. Convert then wrote the
	// file and returned a nil error: review finding A5 measured a 10,642,129-byte output
	// left behind by a conversion the caller had cancelled. Re-check before committing
	// anything to disk, and report the cancellation instead of the result.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := writeFileAtomic(in.Output, enc.Data, 0o644); err != nil {
		return nil, stageErr(StageWrite, err)
	}

	res.Output = in.Output
	res.Width, res.Height = jpg.W, jpg.H
	res.Model = meta.Model
	res.GainMapChannels = enc.GainMapChannels
	res.MaxBoostStops = enc.MaxBoostStops
	res.OutputBytes = len(enc.Data)
	res.ElapsedMs = time.Since(t0).Milliseconds()
	log.Debug("done", "bytes", res.OutputBytes, "elapsed_ms", res.ElapsedMs)
	return res, nil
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

// linearizeSRGB converts a gamma-sRGB image to scene-linear.
func linearizeSRGB(jpg *imaging.Image) *imaging.Image {
	out := imaging.New(jpg.W, jpg.H)
	imaging.ParallelRows(jpg.H, func(y0, y1 int) {
		for i := y0 * jpg.W * 3; i < y1*jpg.W*3; i++ {
			out.Pix[i] = color.SRGBDecode(jpg.Pix[i])
		}
	})
	return out
}
