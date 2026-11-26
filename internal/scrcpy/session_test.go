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
