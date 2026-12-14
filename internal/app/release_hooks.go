package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"

	toml "github.com/pelletier/go-toml/v2"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/util"
)

type releaseConfig struct {
	Release struct {
		Hook []string `toml:"hook"`
	} `toml:"release"`
}

// loadReleaseHooks reads [release] hook from the repo's .rgit.toml; no file means no hooks.
// Unknown keys and wrong types are errors.
func loadReleaseHooks(top string) ([]string, error) {
	b, err := util.ReadFileInRoot(top, ".rgit.toml")
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var cfg releaseConfig
	if err := toml.NewDecoder(bytes.NewReader(b)).DisallowUnknownFields().Decode(&cfg); err != nil {
		if sm, ok := errors.AsType[*toml.StrictMissingError](err); ok {
			return nil, fmt.Errorf(".rgit.toml: unknown key\n%s", sm.String())
		}
		return nil, fmt.Errorf(".rgit.toml: %w", err)
	}
	return cfg.Release.Hook, nil
}

// releaseHooksResume finds where a rerun with hooks picks up: tagOut when the tag is on the
// remote and locally at the pushed chore(release) commit (go straight to the hooks); untagged
// when that commit is pushed with no tag anywhere (the PR route: tag it, then hooks).
func releaseHooksResume(top, remote, tag string, d landDeps) (sha string, tagOut, untagged bool) {
	subject := "chore(release): " + tag
	if s, ok := resumableTag(top, tag, d); ok {
		if _, err := d.git.run(top, "merge-base", "--is-ancestor", s, "HEAD"); err != nil {
			return "", false, false
		}
		out, err := d.git.run(top, "ls-remote", "--tags", remote, "refs/tags/"+tag)
		if err == nil && strings.TrimSpace(out) != "" {
			return s, true, false
		}
		return "", false, false
	}
	if _, err := d.git.run(top, "rev-parse", "-q", "--verify", "refs/tags/"+tag); err == nil {
		return "", false, false
	}
	if out, err := d.git.run(top, "ls-remote", "--tags", remote, "refs/tags/"+tag); err != nil || strings.TrimSpace(out) != "" {
		return "", false, false
	}
	out, err := d.git.run(top, "log", "--fixed-strings", "--grep="+subject, "--format=%H%x09%s", "@{u}")
	if err != nil {
		return "", false, false
	}
	for line := range strings.SplitSeq(out, "\n") {
		h, s, ok := strings.Cut(strings.TrimSpace(line), "\t")
		if !ok || s != subject {
			continue
		}
		if _, err := d.git.run(top, "merge-base", "--is-ancestor", h, "HEAD"); err == nil {
			return h, false, true
		}
	}
	return "", false, false
}

// printReleaseHooksDry says what the hooks would do; nothing runs.
func printReleaseHooksDry(top string, hooks []string, d landDeps) {
	for i, h := range hooks {
		fmt.Fprintf(d.stdout, "%s: would run hook %d/%d: %s\n", top, i+1, len(hooks), h)
	}
	fmt.Fprintln(d.stdout, top+": would land any commits the hooks make")
}

// runReleaseHooks runs each hook in order from the repo root, then lands whatever commits they made.
func runReleaseHooks(ctx context.Context, top, landTarget, remote, tag, ver, sha string, hooks []string, d landDeps) exitcode.Code {
	env := append(os.Environ(),
		"RGIT_RELEASE_VERSION="+ver,
		"RGIT_RELEASE_TAG="+tag,
		"RGIT_RELEASE_SHA="+sha,
		"RGIT_RELEASE_REPO="+top,
		"RGIT_RELEASE_REMOTE="+remote,
	)
	for i, h := range hooks {
		fmt.Fprintf(d.stderr, "%s: hook %d/%d: %s\n", top, i+1, len(hooks), h)
		cmd := exec.CommandContext(ctx, "sh", "-c", h) //nolint:gosec // hooks are committed repo code, trusted like the gate
		cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = top, env, d.stderr, d.stderr
		if err := cmd.Run(); err != nil {
			status := -1
			if ee, ok := errors.AsType[*exec.ExitError](err); ok {
				status = ee.ExitCode()
			}
			fmt.Fprintf(d.stderr, "%s: hook %d failed (exit %d); rerun rgit release %s to resume\n", top, i+1, status, tag)
			return exitcode.LandRed
		}
	}
	head, err := d.git.run(top, "rev-parse", "HEAD")
	if err == nil && strings.TrimSpace(head) == sha {
		return exitcode.Success
	}
	res := landOne(landTarget, d)
	printLandResults([]landResult{res}, false, d)
	if res.Kind == landRed {
		return exitcode.LandRed
	}
	if res.Kind != landPushed {
		fmt.Fprintln(d.stderr, "rgit release: hook commits not pushed directly; they land after merging")
		return exitcode.LandSkipped
	}
	return exitcode.Success
}
