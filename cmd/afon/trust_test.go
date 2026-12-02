package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// withYes sets --yes for one test.
func withYes(t *testing.T, v bool) {
	t.Helper()
	prev := flagYes
	flagYes = v
	t.Cleanup(func() { flagYes = prev })
}

// withTrustedContexts points the allowlist at a temp file with the
// given content ("" → no file at all).
func withTrustedContexts(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "trusted-contexts")
	if content != "" {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	prev := trustedContextsFile
	trustedContextsFile = path
	t.Cleanup(func() { trustedContextsFile = prev })
	return path
}

// isLocalServer is the trust boundary: local addresses pass without a
// prompt, everything else — including anything unparseable — is not
// local (the conservative direction).
func TestIsLocalServer(t *testing.T) {
	cases := []struct {
		server string
		want   bool
	}{
		{"https://127.0.0.1:6443", true},
		{"https://127.0.0.1", true},
		{"http://127.0.0.1:8080", true},
		{"https://localhost:6443", true},
		{"https://LOCALHOST:6443", true},
		{"https://[::1]:6443", true},
		{"https://10.1.2.3:6443", true},
		{"https://172.17.0.2:6443", true},
		{"https://192.168.1.50:6443", true},
		{"https://1.2.3.4:6443", false},
		{"https://8.8.8.8:6443", false},
		{"https://api.example.com:6443", false},
		{"https://k3d-dev-server:6443", false}, // hostname ≠ localhost
		{"", false},
		{"://not a url", false},
		{"not a url", false},
	}
	for _, tc := range cases {
		if got := isLocalServer(tc.server); got != tc.want {
			t.Errorf("isLocalServer(%q) = %v, want %v", tc.server, got, tc.want)
		}
	}
}

// trustedContexts parses the allowlist: trimmed names, # comments and
// blank lines skipped; a missing file is an empty set.
func TestTrustedContexts(t *testing.T) {
	withTrustedContexts(t, "# my clusters\n\nprod\n  staging  \n")
	got := trustedContexts()
	if !got["prod"] || !got["staging"] || len(got) != 2 {
		t.Fatalf("trustedContexts = %v, want {prod staging}", got)
	}

	withTrustedContexts(t, "") // no file written
	if got := trustedContexts(); len(got) != 0 {
		t.Errorf("missing file → %v, want empty", got)
	}
}

// confirmContext pins the gate: local server / trusted context / --yes
// pass silently; everything else refuses on a non-TTY (naming the
// context, server, and both ways out) and prompts on a TTY.
func TestConfirmContext(t *testing.T) {
	const (
		local   = "https://127.0.0.1:6443"
		remote  = "https://1.2.3.4:6443"
		ctxName = "prod"
	)
	// Default the allowlist and prompts to "not approved" for every
	// case; subtests that need content override it (their cleanup
	// restores these).
	withTrustedContexts(t, "")
	withYes(t, false)
	withAutoApprove(t, false)

	silentPass := func(t *testing.T, name, server string) {
		t.Helper()
		withTTY(t, false)
		stdout, stderr, err := captureStdoutStderr(t, func() error {
			return confirmContext(ctxName, server)
		})
		if err != nil {
			t.Fatalf("%s: err = %v, want nil", name, err)
		}
		if stdout != "" || stderr != "" {
			t.Errorf("%s: interacted: stdout=%q stderr=%q", name, stdout, stderr)
		}
	}

	silentPass(t, "local server", local)
	silentPass(t, "fake driver (no server)", "")

	t.Run("trusted context passes", func(t *testing.T) {
		withTrustedContexts(t, "# trusted\n"+ctxName+"\n")
		silentPass(t, "trusted", remote)
	})

	t.Run("--yes passes", func(t *testing.T) {
		withYes(t, true)
		silentPass(t, "--yes", remote)
	})

	t.Run("--auto-approve alias passes", func(t *testing.T) {
		withAutoApprove(t, true)
		silentPass(t, "--auto-approve", remote)
	})

	t.Run("non-tty refuses naming ways out", func(t *testing.T) {
		withTTY(t, false)
		stdout, stderr, err := captureStdoutStderr(t, func() error {
			return confirmContext(ctxName, remote)
		})
		if err == nil {
			t.Fatal("want refusal, got nil")
		}
		for _, want := range []string{
			`non-local context "prod"`, remote, "--yes", "trusted-contexts",
		} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("err = %v, want it to contain %q", err, want)
			}
		}
		if stdout != "" || stderr != "" {
			t.Errorf("refusal wrote output: stdout=%q stderr=%q", stdout, stderr)
		}
	})

	prompted := func(t *testing.T, answer string, wantErr string) {
		t.Helper()
		withTTY(t, true)
		withStdin(t, answer)
		stdout, stderr, err := captureStdoutStderr(t, func() error {
			return confirmContext(ctxName, remote)
		})
		if wantErr == "" {
			if err != nil {
				t.Fatalf("answer %q: err = %v, want nil", answer, err)
			}
		} else if err == nil || !strings.Contains(err.Error(), wantErr) {
			t.Errorf("answer %q: err = %v, want it to contain %q", answer, err, wantErr)
		}
		if stdout != "" {
			t.Errorf("answer %q: prompt leaked to stdout: %q", answer, stdout)
		}
		if !strings.Contains(stderr, `context "prod" targets non-local server`) {
			t.Errorf("answer %q: stderr missing prompt: %q", answer, stderr)
		}
	}

	t.Run("tty y proceeds", func(t *testing.T) { prompted(t, "y\n", "") })
	t.Run("tty yes proceeds", func(t *testing.T) { prompted(t, "yes\n", "") })
	t.Run("tty n aborts", func(t *testing.T) { prompted(t, "n\n", "aborted") })
	t.Run("tty empty aborts", func(t *testing.T) { prompted(t, "", "aborted") })
}

// warnNonLocalContext: silent for local/trusted/empty, one stderr line
// otherwise — plan never refuses.
func TestWarnNonLocalContext(t *testing.T) {
	withTrustedContexts(t, "")

	silent := func(t *testing.T, ctxName, server string) {
		t.Helper()
		stdout, stderr, _ := captureStdoutStderr(t, func() error {
			warnNonLocalContext(ctxName, server)
			return nil
		})
		if stdout != "" || stderr != "" {
			t.Errorf("ctx=%q server=%q: warned anyway: stdout=%q stderr=%q", ctxName, server, stdout, stderr)
		}
	}

	silent(t, "", "https://1.2.3.4:6443") // fake driver: no context
	silent(t, "prod", "https://127.0.0.1:6443")
	silent(t, "prod", "")

	withTrustedContexts(t, "prod\n")
	silent(t, "prod", "https://1.2.3.4:6443")

	withTrustedContexts(t, "")
	stdout, stderr, _ := captureStdoutStderr(t, func() error {
		warnNonLocalContext("prod", "https://1.2.3.4:6443")
		return nil
	})
	if stdout != "" {
		t.Errorf("prompt leaked to stdout: %q", stdout)
	}
	for _, want := range []string{"warning:", `"prod"`, "https://1.2.3.4:6443", "--yes"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr %q missing %q", stderr, want)
		}
	}
}
