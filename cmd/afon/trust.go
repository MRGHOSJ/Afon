package main

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// trustedContextsFile is the allowlist of context names that skip the
// non-local server confirmation: ~/.afon/trusted-contexts, one name per
// line, # comments allowed. A variable so tests point it at a temp
// file. An empty value means "no allowlist file possible".
var trustedContextsFile = defaultTrustedContextsFile()

func defaultTrustedContextsFile() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".afon", "trusted-contexts")
}

// trustedContextsPathDisplay names the allowlist in messages: the
// concrete path when known, the canonical home-relative form otherwise.
func trustedContextsPathDisplay() string {
	if trustedContextsFile != "" {
		return trustedContextsFile
	}
	return "~/.afon/trusted-contexts"
}

// approved reports whether every confirmation prompt is pre-approved:
// --yes is the documented switch (context trust and deletes),
// --auto-approve its hidden alias.
func approved() bool {
	return flagYes || flagAutoApprove
}

// contextGate is when buildDriver checks context trust — it must run
// after the kubeconfig load (the check needs the server URL) and
// before NewFromConfig (the first network I/O of every k8s run).
type contextGate int

const (
	// gateNone: read-only record commands — no check, no message.
	gateNone contextGate = iota
	// gateWarn: plan — one stderr line for a non-local server, never
	// a refusal (plan changes nothing).
	gateWarn
	// gateConfirm: apply and rollback — refuse without --yes (or the
	// interactive prompt) when the server cannot be proven local.
	gateConfirm
)

// run applies the gate's stance to one (context, server) pair.
func (g contextGate) run(ctxName, server string) error {
	switch g {
	case gateConfirm:
		return confirmContext(ctxName, server)
	case gateWarn:
		warnNonLocalContext(ctxName, server)
	}
	return nil
}

// isLocalServer reports whether the API server URL points at this
// machine: localhost, loopback, or an RFC1918/ULA address. Purely
// string based — no DNS lookup, so it never blocks on resolution and
// cannot be swayed by what a resolver returns. Anything it cannot
// prove local (public IPs, other hostnames, parse failures) is not
// local: the conservative direction, since a false "local" skips the
// confirmation entirely.
func isLocalServer(server string) bool {
	if server == "" {
		return false
	}
	u, err := url.Parse(server)
	if err != nil || u.Host == "" {
		return false
	}
	host := u.Hostname() // strips port and IPv6 brackets
	if host == "" {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	return ip.IsLoopback() || ip.IsPrivate()
}

// trustedContexts reads the allowlist into a set. A missing or
// unreadable file yields an empty set — the safe direction: it can
// only cause *more* confirmation, never less.
func trustedContexts() map[string]bool {
	out := map[string]bool{}
	if trustedContextsFile == "" {
		return out
	}
	data, err := os.ReadFile(trustedContextsFile)
	if err != nil {
		return out
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		out[line] = true
	}
	return out
}

// confirmContext gates apply and rollback on trusting the cluster they
// are about to mutate. Three ways past it without a prompt: a local
// server URL (localhost / loopback / RFC1918), the context listed in
// ~/.afon/trusted-contexts, or --yes. Everything else prompts on a
// TTY and refuses on non-interactive stdin — the refusal names the
// context, the server, and both ways out. An empty server (the fake
// driver) has no cluster to distrust and passes. Plan never calls
// this (it warns via warnNonLocalContext instead): plan changes
// nothing.
func confirmContext(ctxName, server string) error {
	if server == "" || isLocalServer(server) || trustedContexts()[ctxName] || approved() {
		return nil
	}
	if !stdinIsTerminal() {
		return fmt.Errorf(
			"refusing to continue against non-local context %q (server %s): pass --yes to confirm, or add %q to %s",
			ctxName, server, ctxName, trustedContextsPathDisplay())
	}
	fmt.Fprintf(os.Stderr, "context %q targets non-local server %s; proceed? [y/N] ", ctxName, server)
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && err != io.EOF {
		return fmt.Errorf("reading confirmation: %w", err)
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return nil
	}
	return fmt.Errorf("aborted (context %q, server %s)", ctxName, server)
}

// warnNonLocalContext is plan's read-only stance on the same question:
// name the non-local server on stderr once, never refuse — plan
// touches nothing, and the gate belongs where mutation happens.
func warnNonLocalContext(ctxName, server string) {
	if ctxName == "" || server == "" || isLocalServer(server) || trustedContexts()[ctxName] {
		return
	}
	fmt.Fprintf(os.Stderr,
		"warning: context %q targets non-local server %s; apply/rollback will require --yes (or add %q to %s)\n",
		ctxName, server, ctxName, trustedContextsPathDisplay())
}
