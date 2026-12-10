package scrcpy

import "testing"

func TestParseAllocatedPort(t *testing.T) {
	for _, in := range []struct {
		raw  string
		want int
	}{{"46175\n", 46175}, {"Allocated TCP port: 43210", 43210}} {
		got, err := parseAllocatedPort(in.raw)
		if err != nil || got != in.want {
			t.Fatalf("parseAllocatedPort(%q)=%d,%v want %d", in.raw, got, err, in.want)
		}
	}
	if _, err := parseAllocatedPort("not a port"); err == nil {
		t.Fatal("expected error")
	}
}

func TestSCIDIs31Bit(t *testing.T) {
	for i := 0; i < 100; i++ {
		scid, err := newSCID()
		if err != nil {
			t.Fatal(err)
		}
		if len(scid) != 8 || scid == "00000000" || scid[0] >= '8' {
			t.Fatalf("invalid 31-bit scid: %q", scid)
		}
	}
}

func TestBuildServerArgsUsesForwardTunnel(t *testing.T) {
	args := buildServerArgs(Config{Serial: "192.168.31.182:5555"}, "1234abcd")
	found := false
	for _, arg := range args {
		if arg == "tunnel_forward=true" {
			found = true
		}
	}
	if !found {
		t.Fatal("scrcpy-server must listen on its abstract socket when used with adb forward")
	}
	audioEnabled, audioSource, audioCodec := false, false, false
	for _, arg := range args {
		if arg == "audio=true" {
			audioEnabled = true
		}
		if arg == "audio_source=output" {
			audioSource = true
		}
		if arg == "audio_codec=opus" {
			audioCodec = true
		}
	}
	if !audioEnabled || !audioSource || !audioCodec {
		t.Fatal("scrcpy audio return must use system output with Opus")
	}
	optionsFound := false
	for _, arg := range args {
		if arg == "video_codec_options=i-frame-interval=1" {
			optionsFound = true
		}
	}
	if !optionsFound {
		t.Fatal("scrcpy-server must use a short keyframe interval for browser recovery")
	}
}

func TestContainsAbstractSocket(t *testing.T) {
	proc := "Num RefCount Protocol Flags Type St Inode Path\n0000000000000000: 00000002 00000000 00010000 0001 01 12345 @scrcpy_1234abcd\n"
	if !containsAbstractSocket(proc, "scrcpy_1234abcd") {
		t.Fatal("abstract socket should be detected")
	}
	if containsAbstractSocket(proc, "scrcpy_deadbeef") {
		t.Fatal("unrelated socket must not match")
	}
}

func TestBuildServerArgsUsesConfiguredKeyframeInterval(t *testing.T) {
	args := buildServerArgs(Config{Serial: "device", IFrameInterval: 2}, "1234abcd")
	for _, arg := range args {
		if arg == "video_codec_options=i-frame-interval=2" {
			return
		}
	}
	t.Fatal("configured keyframe interval must be passed to scrcpy-server")
}
