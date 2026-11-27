package main

import "testing"

func TestListensOnAllInterfaces(t *testing.T) {
	cases := []struct {
		addr string
		want bool
	}{
		{":17890", true},
		{"0.0.0.0:17890", true},
		{"[::]:17890", true},
		{"127.0.0.1:17890", false},
		{"[::1]:17890", false},
	}
	for _, tc := range cases {
		if got := listensOnAllInterfaces(tc.addr); got != tc.want {
			t.Errorf("listensOnAllInterfaces(%q) = %v, want %v", tc.addr, got, tc.want)
		}
	}
}

func TestDisplayListen(t *testing.T) {
	if got := displayListen(":17890"); got != "http://[::]:17890（IPv4/IPv6 通配监听）" {
		t.Fatalf("displayListen(:17890) = %q", got)
	}
	if got := displayListen("127.0.0.1:17890"); got != "http://127.0.0.1:17890" {
		t.Fatalf("displayListen(loopback) = %q", got)
	}
}
