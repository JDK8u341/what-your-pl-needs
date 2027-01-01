package suites

import (
	"embed"
	"fmt"
	"image"
)

// Decode both sides identically; PNG compression, metadata and filter choice
// are deliberately not part of the acceptance contract.
//
//go:embed testdata/published-render/*.png
var s9Golds embed.FS

func s9RenderQuality(id, n int, candidate *image.NRGBA) error {
	raw, err := s9Golds.ReadFile(fmt.Sprintf("testdata/published-render/s%d-%d.png", id, n))
	if err != nil {
		return err
	}
	gold, err := s9DecodePNGBytes(raw)
	if err != nil {
		return err
	}
	psnr, ssim, rmse, err := s9ImageMetrics(candidate, gold)
	if err != nil {
		return err
	}
	switch id {
	case 82:
		if psnr >= 36 && ssim >= .99 {
			return nil
		}
	case 83:
		if ssim >= .98 && rmse < 3.5/255 {
			return nil
		}
	default:
		return fmt.Errorf("unknown rendering metric for #%d", id)
	}
	return fmt.Errorf("image quality: PSNR=%.3f dB SSIM=%.6f RMSE=%.4f/255", psnr, ssim, rmse*255)
}
