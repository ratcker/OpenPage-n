// Package buildlog keeps only known events, never untrusted output from a Dockerfile.
package buildlog

import (
	"slices"
	"strings"
)

type Step struct {
	Stage    string   `json:"stage"`
	Reason   string   `json:"reason"`
	ExitCode *int64   `json:"exit_code,omitempty"`
	Events   []string `json:"events,omitempty"`
}

type Log []Step

// First match per line. Only these literal summaries cross the CI trust boundary.
type pattern struct {
	event, kind string
	matches     []string
}

var patterns = []pattern{
	{"CRITICAL vulnerability blocked", "permanent", []string{"openpage: critical policy denied"}},
	{"Invalid Dockerfile", "permanent", []string{"dockerfile parse error", "unknown instruction:", "error resolving dockerfile path", "failed to parse dockerfile", "expected a dockerfile", "openpage: invalid dockerfile"}},
	{"Invalid build context", "permanent", []string{"openpage: invalid build context"}},
	{"Checkout revision mismatch", "permanent", []string{"checked-out head differs from the requested commit"}},
	{"Repository policy denied", "permanent", []string{"credentials in repository urls are forbidden", "expected a public https repository url", "invalid repository url", "publication is restricted to", "invalid ghcr repository path"}},
	{"Invalid OCI layout", "permanent", []string{"expected an oci image layout", "expected the oci layout version", "expected a fresh oci layout"}},
	{"Invalid checkout path", "permanent", []string{"build path escapes checkout", "build path resolves outside", "build paths must be relative"}},
	{"Authentication denied", "permanent", []string{"unauthorized", "authentication required", "authentication failed", "permission denied", "access denied", "403 forbidden", "401 unauthorized", "denied: requested access"}},
	{"Certificate validation failed", "permanent", []string{"x509:", "certificate verify failed"}},
	{"Source or image not found", "permanent", []string{"repository not found", "manifest unknown", "not our ref", "couldn't find remote ref", "404 not found"}},
	{"Dependency resolution failed", "permanent", []string{"eresolve", "npm error code eusage", "npm err! code eusage", "frozen-lockfile", "err_pnpm_outdated_lockfile"}},
	{"Compilation failed", "permanent", []string{"syntaxerror:", "error ts", "failed to compile", "compilation failed"}},
	{"DNS resolution failed", "transient", []string{"temporary failure in name resolution", "could not resolve host", "no such host", "eai_again", "server misbehaving"}},
	{"Network timeout", "transient", []string{"i/o timeout", "tls handshake timeout", "connection timed out", "etimedout", "context deadline exceeded", "operation timed out"}},
	{"Connection interrupted", "transient", []string{"connection reset", "connection refused", "unexpected eof", "econnreset", "network is unreachable", "remote end hung up", "network timed out", "http/2 stream", "early eof"}},
	{"Rate limited (429)", "transient", []string{"429 too many requests", "toomanyrequests", "status code 429"}},
	{"Upstream unavailable (5xx)", "transient", []string{"502 bad gateway", "503 service unavailable", "504 gateway", "500 internal server error", "returned error: 502", "returned error: 503", "returned error: 504", "status code 503"}},
	{"Trivy database unavailable", "", []string{"openpage: database unavailable"}},
	{"Using previous Trivy database", "", []string{"openpage: database fallback"}},
	{"Trivy database refreshed", "", []string{"openpage: database refreshed"}},
	{"Trivy database reused", "", []string{"openpage: database reused"}},
	{"Trivy scan passed", "", []string{"openpage: scan passed"}},
	{"Invalid image digest", "permanent", []string{"openpage: invalid digest", "expected a sha-256 manifest digest", "invalid manifest digest", "invalid sha-256 digest"}},
	{"Retrieving image manifest", "", []string{"retrieving image manifest"}},
	{"Pushing image", "", []string{"pushing image to", "pushing image "}},
	{"Image push failed", "", []string{"error pushing image", "failed to push"}},
	{"Image pull failed", "", []string{"error pulling image", "failed to pull image", "failed to fetch anonymous token"}},
	{"Out of disk space", "permanent", []string{"no space left on device"}},
	{"Build command failed", "", []string{"error building image", "failed to execute command", "exit status", "non-zero code"}},
	{"Logs unavailable", "", nil},
}

var reasons = []string{"Completed", "Error", "OOMKilled", "Evicted", "NodeLost", "Shutdown", "Preempted", "DeadlineExceeded", "ContainerCannotRun", "ContainerStatusUnknown", "ImagePullBackOff", "ErrImagePull", "Failed", "Succeeded", "Unknown", "InvalidDigest", "ScanRequired", "PolicyDenied", "PipelineRunTimeout", "TaskRunTimeout", "PipelineRunCancelled", "CreateContainerConfigError"}

func Reason(s string) string {
	if slices.Contains(reasons, s) {
		return s
	}
	return "Unknown"
}

func (s *Step) Add(text string) {
	for _, line := range strings.Split(strings.ToLower(text), "\n") {
		for _, p := range patterns {
			if slices.ContainsFunc(p.matches, func(m string) bool { return strings.Contains(line, m) }) {
				if !slices.Contains(s.Events, p.event) {
					s.Events = append(s.Events, p.event)
				}
				break
			}
		}
	}
}

// Limit the persisted tail even when build scripts print every known message.
// Retain policy and permanent failures ahead of progress messages.
func (s *Step) Limit() {
	if len(s.Events) <= 8 {
		return
	}
	keep := make([]string, 0, 8)
	for _, kind := range []string{"permanent", "transient", ""} {
		for _, event := range s.Events {
			for _, p := range patterns {
				if p.event == event && p.kind == kind && len(keep) < 8 {
					keep = append(keep, event)
				}
			}
		}
	}
	s.Events = keep
}

func (l Log) Valid() bool {
	if len(l) == 0 || len(l) > 8 {
		return false
	}
	for _, s := range l {
		if !slices.Contains([]string{"checkout", "build", "scan", "publish", "pipeline"}, s.Stage) || Reason(s.Reason) != s.Reason || len(s.Events) > 8 {
			return false
		}
		for _, ev := range s.Events {
			if !slices.ContainsFunc(patterns, func(p pattern) bool { return p.event == ev }) {
				return false
			}
		}
	}
	return true
}

func (l Log) Kind() string {
	kind := "unknown"
	for _, s := range l {
		if (s.ExitCode != nil && *s.ExitCode == 0) || (s.Reason == "Completed" && s.ExitCode == nil) {
			continue
		}
		switch s.Reason {
		case "PolicyDenied", "ScanRequired", "InvalidDigest", "OOMKilled", "CreateContainerConfigError", "PipelineRunCancelled":
			return "permanent"
		case "Evicted", "NodeLost", "Shutdown", "Preempted":
			kind = "transient"
		}
		if s.Stage == "scan" && s.ExitCode != nil && *s.ExitCode == 42 {
			return "permanent"
		}
		for _, p := range patterns {
			if !slices.Contains(s.Events, p.event) {
				continue
			}
			if p.kind == "permanent" {
				return p.kind
			}
			if p.kind == "transient" {
				kind = p.kind
			}
		}
	}
	return kind
}
