package httpapi

import (
	"gomirror/internal/scrcpy"
	"testing"
)

func TestApplyStreamProfiles(t *testing.T) {
	base := scrcpy.Config{MaxSize: 1920, MaxFPS: 60, BitRate: 10_000_000}
	tests := []struct {
		name, mode, profile        string
		size, fps, bitrate, iframe int
	}{
		{"smooth-mse", "mse", "smooth", 800, 30, 1_400_000, 1},
		{"balanced-mse", "mse", "balanced", 1024, 30, 3_500_000, 1},
		{"quality-mse", "mse", "quality", 1600, 45, 7_000_000, 2},
		{"smooth-webcodecs", "webcodecs", "smooth", 960, 30, 1_800_000, 1},
		{"balanced-webcodecs", "webcodecs", "balanced", 1280, 60, 6_000_000, 1},
		{"quality-webcodecs", "webcodecs", "quality", 1920, 60, 10_000_000, 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := applyStreamProfile(base, tt.mode, tt.profile)
			if got.MaxSize != tt.size || got.MaxFPS != tt.fps || got.BitRate != tt.bitrate || got.IFrameInterval != tt.iframe {
				t.Fatalf("unexpected profile: %+v", got)
			}
		})
	}
}

func TestApplyStreamProfileRespectsServerCaps(t *testing.T) {
	base := scrcpy.Config{MaxSize: 800, MaxFPS: 24, BitRate: 2_000_000}
	got := applyStreamProfile(base, "mse", "quality")
	if got.MaxSize != 800 || got.MaxFPS != 24 || got.BitRate != 2_000_000 {
		t.Fatalf("profile must not exceed server caps: %+v", got)
	}
}

func TestNormalizeStreamProfile(t *testing.T) {
	if got := normalizeStreamProfile("bogus"); got != "balanced" {
		t.Fatalf("got %q", got)
	}
	if got := normalizeStreamProfile(" QUALITY "); got != "quality" {
		t.Fatalf("got %q", got)
	}
}
