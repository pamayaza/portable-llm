package runtime

import (
	"os"
	"testing"
)

func TestFilePerm(t *testing.T) {
	cases := []struct {
		name string
		rel  string
		mode os.FileMode
		want os.FileMode
	}{
		{"server without mode bits", "llama-server", 0, 0o755},
		{"server exe without mode bits", "build/bin/llama-server.exe", 0, 0o755},
		{"server with upper case name", "LLAMA-SERVER", 0o644, 0o755},
		{"other file without mode bits", "ggml.dll", 0, 0o644},
		{"library without mode bits", "lib/libllama.so", 0o644, 0o644},
		{"other file the zip marks executable", "llama-cli", 0o755, 0o755},
		{"license is never executable", "LICENSE.txt", 0o644, 0o644},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := filePerm(c.rel, c.mode); got != c.want {
				t.Fatalf("filePerm(%q, %v) = %v, want %v", c.rel, c.mode, got, c.want)
			}
		})
	}
}
