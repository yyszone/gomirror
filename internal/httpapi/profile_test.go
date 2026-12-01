package httpapi

import (
	"testing"

	"gomirror/internal/scrcpy"
)

func TestApplyBrowserProfile(t *testing.T) {
	base := scrcpy.Config{MaxSize: 1600, MaxFPS: 60, BitRate: 8_000_000}
	mse := applyBrowserProfile(base, "mse")
	if mse.MaxSize != 1024 || mse.MaxFPS != 30 || mse.BitRate != 3_500_000 {
		t.Fatalf("unexpected MSE profile: %+v", mse)
	}
	webcodecs := applyBrowserProfile(base, "webcodecs")
	if webcodecs != base {
		t.Fatalf("WebCodecs profile should preserve configured quality: got %+v want %+v", webcodecs, base)
	}
	custom := applyBrowserProfile(scrcpy.Config{MaxSize: 800, MaxFPS: 24, BitRate: 2_000_000}, "mse")
	if custom.MaxSize != 800 || custom.MaxFPS != 24 || custom.BitRate != 2_000_000 {
		t.Fatalf("MSE profile must not increase user limits: %+v", custom)
	}
}
