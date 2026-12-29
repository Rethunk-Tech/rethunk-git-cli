// Package gitx is the sole place in rgit permitted to exec git. Everything
// else — hooks, pathspec matching, trailers, credential prompting, index
// bookkeeping — is git's own job; see AGENTS.md § Delegation boundary.
//
// Every method distinguishes three outcomes:
//
//   - git ran and gave a normal negative answer (e.g. a revision that does
//     not exist): reported through the method's own return values, err is
//     nil.
//   - git ran but exited in a way the method does not treat as a plain
//     answer (a hook rejection, a malformed pathspec): reported as a
//     *GitError.
//   - git could not be run or waited on at all (binary missing, context
//     canceled): reported as a *ExecError.
//
// Callers never need to pattern-match stderr text to tell these apart.
package gitx

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/term"
)

// Repo wraps git invocations rooted at a working directory. dir need not be
// the top of the worktree; git resolves that itself via -C.
type Repo struct {
	root           string
	env            []string
	coreBoolOnce   sync.Once
	coreBoolErr    error
	ignoreCase     bool
	fileMode       bool
	sparseCheckout bool
	autocrlfOnce   sync.Once
	autocrlf       string
	autocrlfErr    error
	// headLive is set while an OnlyIndex seeded from a real HEAD commit is
	// open: rgit commits are serialized, so CommittableBase need not probe.
	headLive atomic.Bool
}

// New returns a Repo rooted at dir.
//
// If the caller has not already set GIT_TERMINAL_PROMPT in its own
// environment, New sets it to "0" for every invocation whenever stdin is
// not a terminal, so a credential or GPG prompt fails fast instead of
// hanging a non-interactive caller forever. A caller-supplied value is
// always respected.
func New(dir string) *Repo {
	return &Repo{root: dir, env: childEnv()}
}

func childEnv() []string {
	env := os.Environ()
	if _, isSet := os.LookupEnv("GIT_TERMINAL_PROMPT"); !isSet {
		if !term.IsTerminal(int(os.Stdin.Fd())) {
			env = append(env, "GIT_TERMINAL_PROMPT=0")
		}
	}
	return env
}

// Command builds a git invocation (no -C: the caller sets Dir) with New's
// environment and the fsmonitor override, for callers that need git's
// combined output or a process they manage themselves, such as land.
func Command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", append(slices.Clone(NoFsmonitor), args...)...) //nolint:gosec // argv is constructed by rgit, never a shell string
	cmd.Env = childEnv()
	return cmd
}

// Reroot returns a Repo pointed at a different directory, reusing r's
// already-computed environment (New's own GIT_TERMINAL_PROMPT detection)
// rather than probing it a second time for the same process -- for a
// caller that must query git relative to one directory (e.g. the
// invocation directory, to learn the repository root) before it can build
// the Repo it actually means to keep.
func (r *Repo) Reroot(dir string) *Repo {
	return &Repo{root: dir, env: r.env}
}

// WithIndexFile returns a Repo whose git invocations use path as
// GIT_INDEX_FILE. The process environment is left alone: Repo already
// carries env, and construction must not mutate the process.
func (r *Repo) WithIndexFile(path string) *Repo {
	return &Repo{root: r.root, env: withEnv(r.env, "GIT_INDEX_FILE", path)}
}

// Result is the raw outcome of a git invocation that ran to completion,
// whatever its exit status. A non-zero ExitCode is not itself an error —
// see the package doc for how individual methods interpret it.
type Result struct {
	Stdout   []byte
	Stderr   []byte
	ExitCode int
}

// ExecError means git could not be executed or waited on at all: the
// binary was missing, the working directory was invalid, or the process
// was killed. It is never returned for an exit code git itself chose.
type ExecError struct {
	Args []string
	Err  error
}

func (e *ExecError) Error() string {
	return fmt.Sprintf("git %s: %v", strings.Join(e.Args, " "), e.Err)
}

func (e *ExecError) Unwrap() error { return e.Err }

// GitError means git ran and exited with a status the calling method does
// not recognize as a normal answer — a hook rejection, a malformed
// pathspec, a fatal internal error. Distinct from ExecError, which means
// git never got the chance to exit at all.
type GitError struct {
	Args     []string
	ExitCode int
	Stderr   []byte
	// Stdout is the reason when Stderr is empty: `git commit` prints
	// "nothing to commit" and exits 1 with nothing on stderr.
	Stdout []byte
}

func (e *GitError) Error() string {
	reason := bytes.TrimSpace(e.Stderr)
	if len(reason) == 0 {
		reason = bytes.TrimSpace(e.Stdout)
	}
	return fmt.Sprintf("git %s: exit %d: %s", strings.Join(e.Args, " "), e.ExitCode, reason)
}

// NoFsmonitor forces core.fsmonitor off: a non-boolean value is a program git runs on any
// index-touching verb, and a cloned repository's own config can set it.
var NoFsmonitor = []string{"-c", "core.fsmonitor=false"}

// gitPrefix is the argv every git invocation starts with.
func gitPrefix(root string) []string {
	return append([]string{"-C", root}, NoFsmonitor...)
}

// run executes git with args against the repo root. err is non-nil only
// when git could not be run or waited on; a non-zero exit status is
// reported through Result.ExitCode with err nil, since that is git
// behaving normally, not failing to run.
func (r *Repo) run(ctx context.Context, stdin io.Reader, args ...string) (Result, error) {
	var stdout bytes.Buffer
	res, err := r.runTo(ctx, stdin, &stdout, args...)
	res.Stdout = stdout.Bytes()
	return res, err
}

// runTo is run with git's stdout sent to w as it is produced; the Result's
// Stdout stays empty.
func (r *Repo) runTo(ctx context.Context, stdin io.Reader, w io.Writer, args ...string) (Result, error) {
	full := append(gitPrefix(r.root), args...)
	cmd := exec.CommandContext(ctx, "git", full...) //nolint:gosec // rgit deliberately delegates git-shaped arguments directly, never through a shell
	cmd.Env = r.env
	cmd.Stdin = stdin

	var stderr bytes.Buffer
	cmd.Stdout = w
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			return Result{Stderr: stderr.Bytes(), ExitCode: exitErr.ExitCode()}, nil
		}
		return Result{}, &ExecError{Args: args, Err: err}
	}
	return Result{Stderr: stderr.Bytes()}, nil
}

// gitError builds a *GitError from a completed Result for the given
// logical args (as passed to the exported method, not the -C-prefixed
// form run() actually executed).
func gitError(args []string, res Result) *GitError {
	return &GitError{Args: args, ExitCode: res.ExitCode, Stderr: res.Stderr, Stdout: res.Stdout}
}

// checked runs git and returns stdout, treating any non-zero exit as a
// *GitError. It is the shape of every method that has no "normal negative
// answer" of its own to report.
//
// The methods that do have one -- CatFile, RevParseVerify, MergeBase,
// CheckIgnore, Add -- deliberately do not use it: each reads res.ExitCode
// itself, because folding their negative case into an error is precisely
// what this package's three-outcome contract forbids.
func (r *Repo) checked(ctx context.Context, args ...string) ([]byte, error) {
	return r.checkedStdin(ctx, nil, args...)
}

// checkedStdin is checked with content piped to git's stdin.
func (r *Repo) checkedStdin(ctx context.Context, stdin io.Reader, args ...string) ([]byte, error) {
	res, err := r.run(ctx, stdin, args...)
	if err != nil {
		return nil, err
	}
	if res.ExitCode != 0 {
		return nil, gitError(args, res)
	}
	return res.Stdout, nil
}

// optionalLine runs a query whose non-zero exit IS a normal negative
// answer -- "no such revision", "no common ancestor" -- and returns its
// single-line stdout. ok=false with err=nil is the expected outcome there,
// which is why these cannot go through checked: turning that answer into a
// *GitError is exactly what the package's three-outcome contract forbids.
func (r *Repo) optionalLine(ctx context.Context, args ...string) (line string, ok bool, err error) {
	res, err := r.run(ctx, nil, args...)
	if err != nil {
		return "", false, err
	}
	if res.ExitCode != 0 {
		return "", false, nil
	}
	return strings.TrimSpace(string(res.Stdout)), true, nil
}

// checkedLine is checked with surrounding whitespace stripped, for the git
// queries that answer with exactly one value.
func (r *Repo) checkedLine(ctx context.Context, args ...string) (string, error) {
	out, err := r.checked(ctx, args...)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// CatFile reads the blob at rev:path (e.g. "HEAD:auth.go"). To blob
// synthesis, a path absent from rev is a normal case — an untracked file has no HEAD blob — so exists reports
// that distinction directly rather than making callers inspect stderr.
func (r *Repo) CatFile(ctx context.Context, rev, path string) (content []byte, exists bool, err error) {
	args := []string{"cat-file", "-p", rev + ":" + path}
	res, err := r.run(ctx, nil, args...)
	if err != nil {
		return nil, false, err
	}
	if res.ExitCode != 0 {
		err := r.catFileFailure(ctx, rev, path, args, res)
		return nil, false, err
	}
	return res.Stdout, true, nil
}

// catFileFailure preserves the normal absent-path answer while surfacing a
// known-but-unreadable promisor object. A tree lookup is the distinction
// cat-file -p itself does not expose: it reports both cases as exit 128.
func (r *Repo) catFileFailure(ctx context.Context, rev, path string, args []string, res Result) error {
	known, submodule, err := r.catFilePathStatus(ctx, rev, path)
	if err != nil {
		return err
	}
	if !known || submodule {
		return nil
	}
	return gitError(args, res)
}

func (r *Repo) catFilePathStatus(ctx context.Context, rev, path string) (known, submodule bool, err error) {
	if rev == "" {
		mode, found, err := r.LsFilesStage(ctx, path)
		if err != nil {
			return false, false, err
		}
		return found, found && mode == "160000", nil
	}
	res, err := r.run(ctx, nil, "ls-tree", rev, "--", path)
	if err != nil {
		return false, false, err
	}
	if res.ExitCode != 0 {
		// Preserve CatFile's existing normal-negative answer for a bad
		// revision. A valid revision with no matching output is handled
		// identically below.
		return false, false, nil
	}
	line := strings.TrimRight(string(res.Stdout), "\n")
	if line == "" {
		return false, false, nil
	}
	entry, err := parseLsTreeLine(line)
	if err != nil {
		return false, false, err
	}
	return true, entry.Type == "commit" || entry.Mode == "160000", nil
}

// CatFileSample reads at most limit bytes of the blob at rev:path via `git
// cat-file -p`, for a caller that only needs to sniff a leading sample of
// content -- classifying a path as binary never inspects more than
// util.BinarySampleLimit bytes, so materializing an entire, possibly huge,
// tracked blob into memory just to answer that question is wasted work.
// Git is still the one reading and decompressing the object; this only
// stops Go from copying more of its stdout than the caller asked for, so
// the delegation boundary (AGENTS.md) holds -- nothing here parses a git
// object itself.
//
// exists reports the same "absent from rev" distinction CatFile does: a
// non-zero exit (bad revision, path not in the tree) is folded into
// exists=false rather than a *GitError, since both mean "there is nothing
// at that rev" to this call's caller.
func (r *Repo) CatFileSample(ctx context.Context, rev, path string, limit int) (sample []byte, exists bool, err error) {
	args := []string{"cat-file", "-p", rev + ":" + path}
	full := append(gitPrefix(r.root), args...)
	cmd := exec.CommandContext(ctx, "git", full...) //nolint:gosec // rev:path is a git object selector passed as one argv element, never shell code
	cmd.Env = r.env
	// Every other helper in this package buffers stderr through run()'s own
	// bytes.Buffer; this one builds its *exec.Cmd by hand (it needs
	// StdoutPipe, which run() does not expose) and left Stderr unset. A nil
	// Stderr is not actually inherited -- os/exec's own Start (childStderr /
	// writerDescriptor) connects it to os.DevNull whether or not Run itself
	// is used, so this was never leaking git's cat-file noise to rgit's own
	// stderr. It is still worth buffering explicitly: every other exit path
	// in this package is consistent about it, an explicit buffer means the
	// content is available rather than silently discarded should a future
	// error path here ever want to report it, and it avoids a DevNull open
	// on every call for no benefit.
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	stdout, perr := cmd.StdoutPipe()
	if perr != nil {
		return nil, false, &ExecError{Args: args, Err: perr}
	}
	if serr := cmd.Start(); serr != nil {
		return nil, false, &ExecError{Args: args, Err: serr}
	}

	buf := make([]byte, limit)
	n, rerr := io.ReadFull(stdout, buf)
	switch {
	case rerr == nil:
		// The blob holds at least limit bytes: enough is already known, so
		// the process is killed rather than drained -- reading the rest of
		// a multi-gigabyte blob just to let git exit on its own would
		// defeat the point of sampling it.
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return buf[:n], true, nil
	case errors.Is(rerr, io.EOF), errors.Is(rerr, io.ErrUnexpectedEOF):
		// The whole blob fit inside limit (or there was nothing at all);
		// either way stdout is drained, so Wait needs no draining of its
		// own to observe the real exit status.
	default:
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, false, &ExecError{Args: args, Err: rerr}
	}

	if werr := cmd.Wait(); werr != nil {
		if exitErr, ok := errors.AsType[*exec.ExitError](werr); ok {
			res := Result{ExitCode: exitErr.ExitCode(), Stderr: stderr.Bytes()}
			err := r.catFileFailure(ctx, rev, path, args, res)
			return nil, false, err
		}
		return nil, false, &ExecError{Args: args, Err: werr}
	}
	return buf[:n], true, nil
}

// BatchCatFileRequest names one blob to read in a BatchCatFile call: rev
// and path combine the same way CatFile's own rev+":"+path does.
type BatchCatFileRequest struct {
	Rev  string
	Path string
}

// BatchCatFileResult is one BatchCatFile response, in the same order as its
// requests. Exists mirrors CatFile's own convention -- false for a path
// absent from rev, never an error.
type BatchCatFileResult struct {
	Content []byte
	Exists  bool

	// TooLarge reports that the blob is larger than BatchCatFileMaxBlob, so
	// Content was discarded rather than materialized. A caller that can only
	// work with whole content must fall back to a file-level answer instead of
	// reading an empty slice as the file's real content.
	TooLarge bool
}

// BatchCatFileMaxBlob bounds one blob's materialized size in a batched read.
// A diff over a whole tree must not hold every side of every changed file in
// memory at once; a generated file or a checked-in artifact can be hundreds
// of megabytes, and git's own numstat reports that file's size without reading
// it. The bound is generous enough that ordinary sources are never affected.
const BatchCatFileMaxBlob = 16 << 20

// BatchCatFile reads every rev:path in requests through one `git cat-file
// --batch` process instead of one `git cat-file -p` subprocess per blob --
// the same content and the same exists convention CatFile itself returns,
// batched for a caller reading many blobs in one pass (internal/diff's own
// per-file scope reads). Results come back in request order.
//
// Writing and reading run concurrently on purpose: `--batch` answers each
// request as it is read, so writing every request first and only then
// reading any response risks a full pipe on either side deadlocking the
// other once there are enough requests queued.
func (r *Repo) BatchCatFile(ctx context.Context, requests []BatchCatFileRequest) ([]BatchCatFileResult, error) {
	if len(requests) == 0 {
		return nil, nil
	}
	selectors := make([]string, len(requests))
	for i, req := range requests {
		if err := rejectBatchSelector(req.Rev, req.Path); err != nil {
			return nil, err
		}
		selectors[i] = req.Rev + ":" + req.Path
	}
	results, err := r.batchCatFile(ctx, selectors, false)
	if err != nil {
		return nil, err
	}
	if err := r.retryPromisorBatchMisses(ctx, requests, results); err != nil {
		return nil, err
	}
	return results, nil
}

// BatchCheckSizes returns each rev:path's object size through one `git
// cat-file --batch-check`, reading no content. A selector git cannot answer
// is size 0: sizes only budget a later read, which reports the miss itself.
func (r *Repo) BatchCheckSizes(ctx context.Context, requests []BatchCatFileRequest) ([]int64, error) {
	if len(requests) == 0 {
		return nil, nil
	}
	var stdin bytes.Buffer
	for _, req := range requests {
		if err := rejectBatchSelector(req.Rev, req.Path); err != nil {
			return nil, err
		}
		stdin.WriteString(req.Rev + ":" + req.Path + "\n")
	}
	out, err := r.checkedStdin(ctx, &stdin, "cat-file", "--batch-check=%(objectsize)")
	if err != nil {
		return nil, err
	}
	lines := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	if len(lines) != len(requests) {
		return nil, fmt.Errorf("gitx: cat-file --batch-check: %d answers for %d requests", len(lines), len(requests))
	}
	sizes := make([]int64, len(lines))
	for i, line := range lines {
		// Anything but a bare number is git's "<selector> missing" form.
		sizes[i], _ = strconv.ParseInt(line, 10, 64)
	}
	return sizes, nil
}

// batchCatFile answers each selector line through one `git cat-file --batch`.
// blobsOnly reports any other object type as absent.
func (r *Repo) batchCatFile(ctx context.Context, selectors []string, blobsOnly bool) ([]BatchCatFileResult, error) {
	args := []string{"cat-file", "--batch"}
	full := append(gitPrefix(r.root), args...)
	cmd := exec.CommandContext(ctx, "git", full...) //nolint:gosec // argv is fixed (git -C root cat-file --batch); rev:path selectors travel over stdin, never argv
	cmd.Env = r.env

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, &ExecError{Args: args, Err: err}
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, &ExecError{Args: args, Err: err}
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	if err := cmd.Start(); err != nil {
		return nil, &ExecError{Args: args, Err: err}
	}

	writeErrCh := make(chan error, 1)
	go func() {
		w := bufio.NewWriter(stdin)
		for _, selector := range selectors {
			if _, err := fmt.Fprintf(w, "%s\n", selector); err != nil {
				writeErrCh <- err
				_ = stdin.Close()
				return
			}
		}
		err := w.Flush()
		_ = stdin.Close()
		writeErrCh <- err
	}()

	results, readErr := readCatFileBatchResponses(stdout, len(selectors), BatchCatFileMaxBlob, blobsOnly)

	// The writer goroutine's own error only matters when reading did not
	// already fail: a write failure past the point every response was
	// already read (an early git exit, most commonly) is moot, and
	// reporting it instead of the real read error would hide the cause.
	writeErr := <-writeErrCh
	if readErr != nil {
		_ = cmd.Wait()
		return nil, readErr
	}
	if writeErr != nil {
		_ = cmd.Wait()
		return nil, &ExecError{Args: args, Err: writeErr}
	}
	if err := cmd.Wait(); err != nil {
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			return nil, &GitError{Args: args, ExitCode: exitErr.ExitCode(), Stderr: stderr.Bytes()}
		}
		return nil, &ExecError{Args: args, Err: fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))}
	}
	return results, nil
}

// retryPromisorBatchMisses fills --batch "missing" slots that ls-tree still
// knows: --batch does not fetch, so an available promisor remote is retried
// through CatFileSample at the same maxBlob bound.
func (r *Repo) retryPromisorBatchMisses(ctx context.Context, requests []BatchCatFileRequest, results []BatchCatFileResult) error {
	for i, req := range requests {
		if results[i].Exists {
			continue
		}
		known, submodule, err := r.catFilePathStatus(ctx, req.Rev, req.Path)
		if err != nil {
			return err
		}
		if !known || submodule {
			continue
		}
		sample, exists, err := r.CatFileSample(ctx, req.Rev, req.Path, BatchCatFileMaxBlob+1)
		if err != nil {
			return err
		}
		if !exists {
			continue
		}
		if len(sample) > BatchCatFileMaxBlob {
			results[i] = BatchCatFileResult{Exists: true, TooLarge: true}
			continue
		}
		results[i] = BatchCatFileResult{Content: sample, Exists: true}
	}
	return nil
}

// readCatFileBatchResponses parses exactly count responses off r, in the
// three shapes `git cat-file --batch` ever writes: "<sha> <type> <size>\n"
// followed by exactly size content bytes and a trailing newline; "<object>
// missing\n" with no content at all; or "<sha> submodule\n", also with no
// content -- git's answer for a gitlink entry (mode 160000), which has no
// blob to read. The object name echoed back in the missing case is the
// literal request string, which unlike a sha or type may itself contain
// spaces (a pathspec with a space in it) -- tested by suffix, not by a
// fixed field count, for exactly that reason.
//
// The submodule shape is treated as Exists=false, not a fourth outcome:
// CatFile (singular, "-p") already reports a submodule path that way,
// because `cat-file -p rev:path` on a gitlink exits non-zero and that hits
// CatFile's own exists=false convention. Answering differently here would
// let prefetchBlobs' cache and contentSide.read's live CatFile fallback
// disagree about the same (rev, path) -- see blobCache's own doc comment
// in internal/diff/scope.go.
// rejectBatchSelector refuses a rev or path that would break cat-file
// --batch's line-oriented stdin protocol: each request is "rev:path\n", so
// a newline (or a NUL that C-string APIs would truncate) in either field
// would inject or drop a selector rather than name the object the caller
// asked for.
func rejectBatchSelector(rev, path string) error {
	if strings.ContainsAny(rev, "\n\x00") || strings.ContainsAny(path, "\n\x00") {
		return fmt.Errorf("gitx: cat-file --batch: revision or path contains a newline or NUL")
	}
	return nil
}

func readCatFileBatchResponses(r io.Reader, count, maxBlob int, blobsOnly bool) ([]BatchCatFileResult, error) {
	br := bufio.NewReader(r)
	results := make([]BatchCatFileResult, count)
	for i := range count {
		header, err := br.ReadString('\n')
		if err != nil {
			return nil, fmt.Errorf("gitx: cat-file --batch: reading response %d of %d: %w", i+1, count, err)
		}
		header = strings.TrimSuffix(header, "\n")
		if strings.HasSuffix(header, " missing") {
			results[i] = BatchCatFileResult{Exists: false}
			continue
		}
		fields := strings.Fields(header)
		if len(fields) == 2 && fields[1] == "submodule" {
			results[i] = BatchCatFileResult{Exists: false}
			continue
		}
		if len(fields) != 3 {
			return nil, fmt.Errorf("gitx: cat-file --batch: malformed response header %q", header)
		}
		size, serr := strconv.Atoi(fields[2])
		if serr != nil || size < 0 {
			return nil, fmt.Errorf("gitx: cat-file --batch: malformed size in header %q", header)
		}
		if size > maxBlob || (blobsOnly && fields[1] != "blob") {
			// Drained rather than buffered: the response still has to be
			// consumed for the next header to be readable, but its bytes are
			// discarded as they stream past, so a huge blob costs no memory.
			if _, err := io.CopyN(io.Discard, br, int64(size)); err != nil {
				return nil, fmt.Errorf("gitx: cat-file --batch: discarding %d content bytes for response %d of %d: %w", size, i+1, count, err)
			}
			if _, err := br.Discard(1); err != nil {
				return nil, fmt.Errorf("gitx: cat-file --batch: reading trailing newline for response %d of %d: %w", i+1, count, err)
			}
			results[i] = BatchCatFileResult{Exists: size > maxBlob, TooLarge: size > maxBlob}
			continue
		}
		content := make([]byte, size)
		if _, err := io.ReadFull(br, content); err != nil {
			return nil, fmt.Errorf("gitx: cat-file --batch: reading %d content bytes for response %d of %d: %w", size, i+1, count, err)
		}
		if _, err := br.Discard(1); err != nil { // the content's own trailing newline
			return nil, fmt.Errorf("gitx: cat-file --batch: reading trailing newline for response %d of %d: %w", i+1, count, err)
		}
		results[i] = BatchCatFileResult{Content: content, Exists: true}
	}
	return results, nil
}

// HashObject writes content as a blob via `git hash-object -w --path
// path --stdin`. --path is mandatory here, not optional: without it,
// .gitattributes clean filters and LFS normalization are bypassed.
func (r *Repo) HashObject(ctx context.Context, path string, content []byte) (sha string, err error) {
	out, err := r.checkedStdin(ctx, bytes.NewReader(content), "hash-object", "-w", "--path", path, "--stdin")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// EmptyTree returns the SHA of the empty tree, computed rather than
// hardcoded so it is correct under both sha1 and sha256 object formats.
// It is the comparison base for an unborn branch: on a repository with no
// commits there is no HEAD to diff against, and every tracked path is an
// addition relative to nothing.
//
// Reads from an explicit empty stdin rather than a null-device path: this
// binary ships a windows/amd64 build, and a literal "/dev/null" argument is
// a platform assumption this package has no need to make when git already
// accepts an empty --stdin portably.
func (r *Repo) EmptyTree(ctx context.Context) (sha string, err error) {
	out, err := r.checkedStdin(ctx, bytes.NewReader(nil), "hash-object", "-t", "tree", "--stdin")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// CommittableBase is the tree a commit builds on: HEAD, or the empty tree on
// an unborn branch, where HEAD names no commit and `git diff HEAD` or
// `git read-tree HEAD` fails outright. Every tracked path then reads as an
// addition, which is what the root commit will record.
func (r *Repo) CommittableBase(ctx context.Context) (string, error) {
	if r.headLive.Load() {
		return "HEAD", nil
	}
	if _, ok, err := r.RevParseVerify(ctx, "HEAD"); err != nil {
		return "", err
	} else if ok {
		return "HEAD", nil
	}
	return r.EmptyTree(ctx)
}

// IndexEntry is one stage-0 entry for UpdateIndexEntries.
type IndexEntry struct{ Mode, SHA, Path string }

// UpdateIndexEntries stages entries directly, as the final step of blob
// synthesis, in one `git update-index -z --index-info` however many there are.
func (r *Repo) UpdateIndexEntries(ctx context.Context, entries []IndexEntry) error {
	if len(entries) == 0 {
		return nil
	}
	var info bytes.Buffer
	for _, e := range entries {
		fmt.Fprintf(&info, "%s %s\t%s\x00", e.Mode, e.SHA, e.Path)
	}
	_, err := r.checkedStdin(ctx, &info, "update-index", "-z", "--index-info")
	return err
}

// RemoveFromIndex stages the deletion of path whether or not the worktree copy exists.
func (r *Repo) RemoveFromIndex(ctx context.Context, path string) error {
	_, err := r.checked(ctx, "update-index", "--force-remove", "--", path)
	return err
}

// Add stages pathspecs verbatim via `git add --`, for targets that are
// plain paths rather than symbol anchors. Staging by path is plain
// `git add <pathspec>`, delegated rather than synthesized,
// so every pathspec form (globs, ":(exclude)...") keeps working exactly
// as it does under bash git.
func (r *Repo) Add(ctx context.Context, pathspecs ...string) error {
	return r.add(ctx, false, pathspecs)
}

// AddTracked is Add for pathspecs that stage only what git already tracks (`git add -u`), the way
// `git commit --only` treats a directory or glob.
func (r *Repo) AddTracked(ctx context.Context, pathspecs ...string) error {
	return r.add(ctx, true, pathspecs)
}

func (r *Repo) add(ctx context.Context, tracked bool, pathspecs []string) error {
	cmd := []string{"add"}
	if tracked {
		cmd = append(cmd, "-u")
	}
	args := append(slices.Clone(cmd), append([]string{"--"}, pathspecs...)...)
	res, err := r.run(ctx, nil, args...)
	if err != nil {
		return err
	}
	if res.ExitCode == 0 {
		return nil
	}
	// git add is all-or-nothing: one bad pathspec fails the whole
	// invocation and stages none of the others. A path whose removal is
	// already staged is exactly that -- it matches nothing in either the
	// worktree or the index -- so tolerating it here must not cost every
	// other named path its staging. Classify each pathspec on its own with
	// a non-mutating --dry-run before staging anything, so a genuine bad
	// pathspec is still reported, and reported before any of the good ones
	// are staged.
	var remaining []string
	for _, spec := range pathspecs {
		dry, derr := r.run(ctx, nil, append(slices.Clone(cmd), "--dry-run", "--", spec)...)
		if derr != nil {
			return derr
		}
		if dry.ExitCode == 0 {
			remaining = append(remaining, spec)
			continue
		}
		// Naming something already staged exactly as asked is not an error
		// -- the commit will include it either way -- and failing here
		// would make `rgit commit <path>` unusable after a `git rm`.
		if staged, serr := r.hasStagedChange(ctx, []string{spec}); serr == nil && staged {
			continue
		}
		// Tracked in HEAD but gone from the index while the worktree copy
		// matches .gitignore: add refuses it as ignored, yet the removal
		// is exactly what was asked to be committed.
		// A skip-worktree or assume-unchanged entry is hidden on purpose, not removed.
		if !tracked {
			flagged, ierr := r.LsFilesTracked(ctx, "-v", "--", spec)
			plain := ierr == nil
			for _, line := range flagged {
				plain = plain && strings.HasPrefix(line, "H ")
			}
			entry, found, lerr := r.LsTreeTolerant(ctx, "HEAD", spec)
			if plain && lerr == nil && found && entry.Type == "blob" {
				if rerr := r.RemoveFromIndex(ctx, entry.Path); rerr != nil {
					return rerr
				}
				continue
			}
		}
		// Report the original combined failure, not the dry-run's own: it
		// names every pathspec the caller typed, which is what the message
		// should show.
		return gitError(args, res)
	}
	if len(remaining) == 0 {
		return nil
	}
	if _, err := r.checked(ctx, append(append(slices.Clone(cmd), "--"), remaining...)...); err != nil {
		return err
	}
	return nil
}

// hasStagedChange reports whether any of pathspecs already differs between
// HEAD and the index.
func (r *Repo) hasStagedChange(ctx context.Context, pathspecs []string) (bool, error) {
	out, err := r.checked(ctx, append([]string{"diff", "--cached", "--name-only", "--"}, pathspecs...)...)
	if err != nil {
		return false, err
	}
	return len(bytes.TrimSpace(out)) > 0, nil
}

// LsTreeEntry is one entry of `git ls-tree` output.
type LsTreeEntry struct {
	Mode string
	Type string
	SHA  string
	Path string
}

// LsTree reads a single path's entry from rev's tree. found is false when
// the path is simply absent from that tree — the normal case when, for
// example, resolving the mode of a file deleted from the worktree.
func (r *Repo) LsTree(ctx context.Context, rev, path string) (entry LsTreeEntry, found bool, err error) {
	out, err := r.checked(ctx, "ls-tree", rev, "--", path)
	if err != nil {
		return LsTreeEntry{}, false, err
	}
	line := strings.TrimRight(string(out), "\n")
	if line == "" {
		return LsTreeEntry{}, false, nil
	}
	entry, perr := parseLsTreeLine(line)
	if perr != nil {
		return LsTreeEntry{}, false, perr
	}
	return entry, true, nil
}

// LsTreeTolerant is LsTree with one git failure folded into the normal
// negative answer: a rev that does not resolve at all, which in practice
// means an unborn branch -- HEAD exists as a ref but names no commit yet.
// A tree that does not exist trivially contains no path, so found=false is
// the honest answer rather than an error every caller has to decode.
// An *ExecError (git could not be run at all) stays a real failure.
//
// Callers asking "is this path in HEAD" want this; callers that genuinely
// need to distinguish "no such tree" from "not in the tree" want LsTree.
func (r *Repo) LsTreeTolerant(ctx context.Context, rev, path string) (LsTreeEntry, bool, error) {
	entry, found, err := r.LsTree(ctx, rev, path)
	if err != nil {
		if _, ok := errors.AsType[*ExecError](err); ok {
			return LsTreeEntry{}, false, err
		}
		return LsTreeEntry{}, false, nil
	}
	return entry, found, nil
}

func parseLsTreeLine(line string) (LsTreeEntry, error) {
	before, after, ok := strings.Cut(line, "\t")
	if !ok {
		return LsTreeEntry{}, fmt.Errorf("gitx: malformed ls-tree line %q", line)
	}
	fields := strings.Fields(before)
	if len(fields) != 3 {
		return LsTreeEntry{}, fmt.Errorf("gitx: malformed ls-tree line %q", line)
	}
	return LsTreeEntry{Mode: fields[0], Type: fields[1], SHA: fields[2], Path: after}, nil
}

// RevParseVerify answers whether rev names a valid object, per
// docs/USAGE.md § Argument shape rule 3 (rgit diff's revision/rev:path
// detection). --quiet makes any non-zero exit the plain "not a revision"
// answer rather than a fatal error, so ok=false, err=nil is the expected
// outcome for an ordinary pathspec or symbol anchor argument.
func (r *Repo) RevParseVerify(ctx context.Context, rev string) (sha string, ok bool, err error) {
	return r.optionalLine(ctx, "rev-parse", "--verify", "--quiet", rev)
}

// IsUnmerged reports whether path has any unmerged index entries, via
// `git ls-files -u`. An empty result is the normal clean-index answer.
func (r *Repo) IsUnmerged(ctx context.Context, path string) (bool, error) {
	out, err := r.checked(ctx, "ls-files", "-u", "--", ":(literal)"+path)
	if err != nil {
		return false, err
	}
	return len(bytes.TrimSpace(out)) > 0, nil
}

// UnmergedPaths returns the set of every path with unmerged index entries,
// in one `git ls-files -u` call.
func (r *Repo) UnmergedPaths(ctx context.Context) (map[string]bool, error) {
	out, err := r.checked(ctx, "ls-files", "-u", "-z")
	if err != nil {
		return nil, err
	}
	paths := map[string]bool{}
	for rec := range strings.SplitSeq(string(out), "\x00") {
		if _, path, ok := strings.Cut(rec, "\t"); ok {
			paths[path] = true
		}
	}
	return paths, nil
}

// SequencerOp reports the active git operation, if any. The pseudo-refs are
// checked in precedence order because git can leave more than one around
// while an operation is being continued.
func (r *Repo) SequencerOp(ctx context.Context) (op string, ok bool, err error) {
	op, _, err = r.OpAndStash(ctx)
	return op, op != "", err
}

// OpAndStash answers SequencerOp and HasStash with one `git cat-file
// --batch-check`, which resolves pseudo-refs (per worktree) like rev-parse.
func (r *Repo) OpAndStash(ctx context.Context) (op string, hasStash bool, err error) {
	names := []string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "REBASE_HEAD", "BISECT_HEAD", "refs/stash"}
	ops := []string{"merge", "cherry-pick", "revert", "rebase", "bisect"}
	args := []string{"cat-file", "--batch-check"}
	res, err := r.run(ctx, strings.NewReader(strings.Join(names, "\n")+"\n"), args...)
	if err != nil {
		return "", false, err
	}
	if res.ExitCode != 0 {
		return "", false, gitError(args, res)
	}
	lines := strings.Split(strings.TrimSpace(string(res.Stdout)), "\n")
	if len(lines) != len(names) {
		return "", false, fmt.Errorf("git cat-file --batch-check answered %d lines for %d names", len(lines), len(names))
	}
	found := func(i int) bool {
		return !strings.HasSuffix(lines[i], " missing") && !strings.HasSuffix(lines[i], " ambiguous")
	}
	for i, name := range ops {
		if found(i) {
			op = name
			break
		}
	}
	return op, found(len(names) - 1), nil
}

// IgnoreCase reports git's core.ignorecase setting. The result is cached for
// the lifetime of this Repo because the setting is repository configuration,
// not invocation state.
func (r *Repo) IgnoreCase(ctx context.Context) (bool, error) {
	err := r.loadCoreBools(ctx)
	return r.ignoreCase, err
}

// TrustExecBit reports git's core.fileMode setting (default true): whether
// the worktree's executable bit is meaningful. Cached like IgnoreCase.
func (r *Repo) TrustExecBit(ctx context.Context) (bool, error) {
	err := r.loadCoreBools(ctx)
	return r.fileMode, err
}

// loadCoreBools reads core.ignorecase, core.filemode and core.sparseCheckout
// in one git config --get-regexp. Missing keys keep defaults: ignorecase
// false, filemode true, sparse false. Exit 1 (no match) is all defaults.
func (r *Repo) loadCoreBools(ctx context.Context) error {
	r.coreBoolOnce.Do(func() {
		r.fileMode = true
		args := []string{"config", "-z", "--type=bool", "--get-regexp", `^core\.(ignorecase|filemode|sparsecheckout)$`}
		res, err := r.run(ctx, nil, args...)
		if err != nil {
			r.coreBoolErr = err
			return
		}
		switch res.ExitCode {
		case 1:
			return
		case 0:
			for _, rec := range SplitNUL(res.Stdout) {
				key, val, ok := strings.Cut(rec, "\n")
				if !ok {
					r.coreBoolErr = fmt.Errorf("git config --get-regexp: malformed entry %q", rec)
					return
				}
				val = strings.TrimSpace(val)
				on := strings.EqualFold(val, "true")
				if !on && !strings.EqualFold(val, "false") {
					r.coreBoolErr = fmt.Errorf("git config %s returned invalid value %q", key, val)
					return
				}
				switch strings.ToLower(key) {
				case "core.ignorecase":
					r.ignoreCase = on
				case "core.filemode":
					r.fileMode = on
				case "core.sparsecheckout":
					r.sparseCheckout = on
				}
			}
		default:
			r.coreBoolErr = gitError(args, res)
		}
	})
	return r.coreBoolErr
}

// NumstatEntry holds the raw fields from one `git diff --numstat -z` record.
// OldPath is set only for a rename, where git names both sides in their own
// fields; Path is the destination (the path the change is reported under).
type NumstatEntry struct {
	Added   string
	Deleted string
	Path    string
	OldPath string

	// OldMode, NewMode and Status are the path's `--raw` record ("100644",
	// "000000" for a side with no entry, and git's status letter). Set only by
	// DiffRawNumstat, and left empty there for a path with no single raw
	// record (an unmerged one), so a reader must treat "" as unknown.
	OldMode, NewMode string
	Status           byte
	// SameObject reports that the raw record names one object for both sides:
	// for a gitlink, a submodule whose recorded commit is unchanged.
	SameObject bool
}

// DiffRawNumstat is DiffNumstat with each entry's modes and status filled in
// from the same process (`git diff --raw --numstat -z`), so a caller needs no
// tree lookup per path to tell a symlink, a gitlink, or an added or deleted
// file apart.
func (r *Repo) DiffRawNumstat(ctx context.Context, extra ...string) ([]NumstatEntry, error) {
	out, err := r.checked(ctx, append(diffArgs("--raw", "--no-abbrev", "--numstat", "-z"), extra...)...)
	if err != nil {
		return nil, err
	}
	return parseRawNumstat(out)
}

// parseRawNumstat reads `git diff --raw --numstat -z` output: every raw
// record (":OLDMODE NEWMODE OLDSHA NEWSHA STATUS", NUL, the path, and for a
// rename or copy a second path) comes first, then the numstat records.
func parseRawNumstat(out []byte) ([]NumstatEntry, error) {
	type raw struct {
		oldMode, newMode string
		status           byte
		same             bool
	}
	byPath := map[string]raw{}
	unmerged := map[string]bool{}
	rest := out
	for bytes.HasPrefix(rest, []byte(":")) {
		meta, tail, ok := bytes.Cut(rest, []byte{0})
		f := strings.Fields(string(meta[1:]))
		if !ok || len(f) != 5 || f[4] == "" {
			return nil, fmt.Errorf("gitx: malformed raw diff record %q", meta)
		}
		paths := 1
		if f[4][0] == 'R' || f[4][0] == 'C' {
			paths = 2
		}
		var pathBytes []byte
		for range paths {
			if pathBytes, tail, ok = bytes.Cut(tail, []byte{0}); !ok || len(pathBytes) == 0 {
				return nil, fmt.Errorf("gitx: raw diff record %q names no path", meta)
			}
		}
		rest = tail
		path := string(pathBytes)
		if f[4][0] == 'U' {
			unmerged[path] = true
			continue
		}
		byPath[path] = raw{oldMode: f[0], newMode: f[1], status: f[4][0], same: f[2] == f[3]}
	}
	entries, err := parseNumstat(rest)
	if err != nil {
		return nil, err
	}
	for i := range entries {
		// An unmerged path has a second, worktree-side record whose modes
		// describe neither index stage.
		if rec, ok := byPath[entries[i].Path]; ok && !unmerged[entries[i].Path] {
			entries[i].OldMode, entries[i].NewMode, entries[i].Status, entries[i].SameObject = rec.oldMode, rec.newMode, rec.status, rec.same
		}
	}
	return entries, nil
}

// DiffNumstat runs `git diff --numstat -z` with the given extra arguments
// (revision ranges, --staged, pathspecs, ...) and returns each entry's
// raw fields. Added/Deleted stay strings because git prints "-" for a binary
// file's counts.
//
// -z is what makes Path a name rather than git's rendering of one.
// core.quotePath=false alone only stops the quoting of non-ASCII bytes: a
// tab, a quote or a backslash in a name is still C-quoted even with it set
// ("we\tird.go", "q\"uote.go"), and a quoted name is not a pathspec, not an
// anchor, and not equal to the same file's name from ChangedPaths'
// -z output -- which made context label a modified tracked file untracked.
// With -z git emits the name as its own bytes, NUL-terminated, and the
// rename shorthand as two separate fields (old, then new) instead of
// "old => new" or "dir/{old => new}/suffix", so no name has to be
// un-escaped or a shorthand split on a delimiter the name may itself hold.
func (r *Repo) DiffNumstat(ctx context.Context, extra ...string) ([]NumstatEntry, error) {
	out, err := r.checked(ctx, append(diffArgs("--numstat", "-z"), extra...)...)
	if err != nil {
		return nil, err
	}
	return parseNumstat(out)
}

// diffArgs is the fixed prefix both diff readers share. core.quotePath=false
// is what keeps a *patch header* usable: git's default C-quotes every
// non-ASCII byte ("caf\303\251.go"). DiffNumstat does not rely on it (it
// passes -z), but DiffPatch's output is git's patch text, which has no
// NUL-terminated form; a patch is the one place the quoting is git's own and
// must stay, which is why the flag is here rather than removed.
// --no-ext-diff and --no-textconv keep a repository's own diff.<driver>.command
// and .textconv from running a program on a read verb: rgit attributes the
// real bytes, so a driver's rewritten output would be wrong as well as unsafe.
func diffArgs(extra ...string) []string {
	return append([]string{"-c", "core.quotePath=false", "diff", "--no-ext-diff", "--no-textconv"}, extra...)
}

// DiffPatch runs `git diff` (no `--numstat`) with the given extra arguments
// and returns git's own patch body unmodified -- the same "pass through
// git's own format" convention as LogLineRange and Blame, and the raw
// counterpart to DiffNumstat's parsed one. A caller wanting both the
// symbol-attributed report and the real patch text passes the identical
// extra arguments to each, guaranteeing the same scope (default/staged/
// unstaged/range) and the same pathspec filter underlies both.
func (r *Repo) DiffPatch(ctx context.Context, extra ...string) ([]byte, error) {
	return r.checked(ctx, append(diffArgs(), extra...)...)
}

// DiffPatchTo is DiffPatch with git's patch streamed to w as git produces
// it, so a caller that only prints the body never holds it.
func (r *Repo) DiffPatchTo(ctx context.Context, w io.Writer, extra ...string) error {
	args := append(diffArgs(), extra...)
	res, err := r.runTo(ctx, nil, w, args...)
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return gitError(args, res)
	}
	return nil
}

// parseNumstat reads `git diff --numstat -z` output: one record per change, a
// "ADDED<TAB>DELETED<TAB>PATH" record NUL-terminated, and -- for a rename --
// that record ending right after the second tab with the source and
// destination names as the next two NUL-terminated fields. Naming a path in
// its own field is what keeps a tab, a quote or a newline in a name intact;
// the newline form would have C-quoted it.
//
// A record that does not fit that shape is an error rather than a skipped
// entry: a caller computing a total from a silently shortened list would
// underreport it with nothing to say why.
func parseNumstat(out []byte) ([]NumstatEntry, error) {
	entries := make([]NumstatEntry, 0, bytes.Count(out, []byte{0})/2)
	for len(out) > 0 {
		record, rest, _ := cutNUL(out)
		out = rest
		if len(record) == 0 {
			continue
		}
		added, rest, ok := bytes.Cut(record, []byte{'\t'})
		deleted, path, found := bytes.Cut(rest, []byte{'\t'})
		if !ok || !found {
			return nil, fmt.Errorf("gitx: malformed numstat record %q", record)
		}
		entry := NumstatEntry{Added: bytesString(added), Deleted: bytesString(deleted), Path: bytesString(path)}
		if len(path) == 0 {
			// A rename: the record carries no name of its own, and the next
			// two fields are the source and the destination. Both are real
			// names, so neither can be the empty field that terminates the
			// output.
			oldPath, next, terminated := cutNUL(out)
			newPath, next, _ := cutNUL(next)
			if !terminated || len(oldPath) == 0 || len(newPath) == 0 {
				return nil, fmt.Errorf("gitx: rename numstat record %q names no pair of paths", record)
			}
			entry.OldPath, entry.Path = bytesString(oldPath), bytesString(newPath)
			out = next
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

func cutNUL(b []byte) (field, rest []byte, terminated bool) {
	field, rest, terminated = bytes.Cut(b, []byte{0})
	if terminated {
		return field, rest, true
	}
	return b, nil, false
}

// bytesString returns an immutable view of git's output. Callers must not
// modify the source bytes while the returned string is in use.
func bytesString(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	//nolint:gosec // b is immutable git output retained by the returned string.
	return unsafe.String(unsafe.SliceData(b), len(b))
}

// CheckIgnore answers whether path is gitignored, via `git check-ignore
// --quiet`. Exit 1 (not ignored) is a plain no, err nil. Any exit other
// than 0 or 1 — check-ignore documents 128 for a fatal error such as an
// invalid path — is a real failure, reported as a *GitError rather than
// folded into ignored=false.
func (r *Repo) CheckIgnore(ctx context.Context, path string) (ignored bool, err error) {
	args := []string{"check-ignore", "--quiet", "--", path}
	res, err := r.withoutPathspecEnv().run(ctx, nil, args...)
	if err != nil {
		return false, err
	}
	switch res.ExitCode {
	case 0:
		return true, nil
	case 1:
		return false, nil
	default:
		return false, gitError(args, res)
	}
}

// CheckIgnoreAll is CheckIgnore for many paths in one `git check-ignore -z
// --stdin`: the set of those that are ignored. One path git cannot answer for
// fails the whole call, so a caller wanting per-path errors asks again singly.
func (r *Repo) CheckIgnoreAll(ctx context.Context, paths []string) (map[string]bool, error) {
	ignored := map[string]bool{}
	if len(paths) == 0 {
		return ignored, nil
	}
	args := []string{"check-ignore", "-z", "--stdin"}
	res, err := r.withoutPathspecEnv().run(ctx, strings.NewReader(strings.Join(paths, "\x00")+"\x00"), args...)
	if err != nil {
		return nil, err
	}
	if res.ExitCode != 0 && res.ExitCode != 1 {
		return nil, gitError(args, res)
	}
	for path := range strings.SplitSeq(string(res.Stdout), "\x00") {
		if path != "" {
			ignored[path] = true
		}
	}
	return ignored, nil
}

// withoutPathspecEnv is r minus the GIT_*_PATHSPECS variables, which
// check-ignore would apply to the one concrete path it is asked about.
func (r *Repo) withoutPathspecEnv() *Repo {
	return &Repo{
		root: r.root,
		env: slices.DeleteFunc(slices.Clone(r.env), func(entry string) bool {
			for _, key := range []string{
				"GIT_LITERAL_PATHSPECS",
				"GIT_GLOB_PATHSPECS",
				"GIT_NOGLOB_PATHSPECS",
				"GIT_ICASE_PATHSPECS",
			} {
				if strings.HasPrefix(entry, key+"=") {
					return true
				}
			}
			return false
		}),
	}
}

// CommitOptions mirrors the subset of `git commit` flags docs/USAGE.md
// exposes on `rgit commit`. Messages is repeatable -m, forwarded to git in
// order; git itself joins repeated -m values as blank-line-separated
// paragraphs, so no joining happens here.
type CommitOptions struct {
	Messages     []string
	MessageFile  string // -F value; "-" reads StdinMessage instead of a real file
	StdinMessage []byte
	ReuseMessage string // --reuse-message=<commit>
	Signoff      bool
	// NoSignoff forwards --no-signoff, which wins over Signoff and commit.signoff.
	NoSignoff bool
	// Cleanup and AllowEmptyMessage forward --cleanup=<Cleanup> and --allow-empty-message.
	Cleanup           string
	AllowEmptyMessage bool
	Trailers          []string // TOKEN:VALUE, forwarded as --trailer
	Amend             bool
	AllowEmpty        bool
	NoVerify          bool
	// NoEdit forwards --no-edit: reuse HEAD's message unchanged. rgit sets
	// this itself when --amend is given with neither -m nor -F, since rgit
	// never opens an editor and reusing HEAD's message is the only
	// sensible reading of "amend, but don't tell me what to say".
	NoEdit bool
	// Fixup and Squash are --fixup and --squash's raw values (e.g.
	// "HEAD~2", "amend:HEAD~2"), forwarded verbatim as
	// --fixup=<Fixup>/--squash=<Squash>. Both generate their own commit
	// message the same way --no-edit does, so the caller may leave
	// Messages and MessageFile empty; git appends any -m given on top of
	// the generated subject rather than rejecting the combination.
	Fixup  string
	Squash string
	// Author and Date forward --author and --date verbatim; plain git
	// passthrough, no rgit-owned semantics.
	Author string
	Date   string
	// ResetAuthor forwards --reset-author: take the author identity from
	// the committer rather than carrying the original forward. git rejects
	// it outside --amend and --fixup=amend: itself, so rgit forwards it
	// rather than policing the combination.
	ResetAuthor bool
	// GPGSign is --gpg-sign, bare or with a key id. GPGSignKeyID holds the
	// key id when one was given; empty means bare --gpg-sign (git signs
	// with the configured default key). NoGPGSign is --no-gpg-sign,
	// overriding commit.gpgsign=true.
	//
	// git's own -S accepts an OPTIONAL attached key id (-Skeyid), but
	// pflag's shorthand parser resolves an optional-value flag's default
	// before checking for an attached value, so -Skeyid misparses as a
	// chain of nonexistent single-letter flags. Only the long form is
	// exposed on rgit's command line; see docs/USAGE.md.
	GPGSign      bool
	GPGSignKeyID string
	NoGPGSign    bool
	// Only commits Only.Repo's private index instead of the real one, then
	// copies the committed paths into the real index.
	Only *OnlyIndex
}

// OnlyIndex is a private index for `rgit commit --only`, seeded with the
// committable base's tree: the caller stages its targets into Repo, and the
// commit is exactly that base plus those targets. The shared index is never
// written before the commit, so concurrent committers in one checkout
// cannot undo each other's staging.
type OnlyIndex struct {
	Repo       *Repo
	Path       string
	BaseCommit string // "" on an unborn branch
	BaseTree   string
	// SymbolPaths are the paths committed by symbol; only those keep work
	// already staged in the real index. A whole-file target replaces the
	// entry, as git commit --only does.
	SymbolPaths map[string]bool
	parent      *Repo
	live        *os.File // flock held for the commit's life; the sweep skips a locked dir
}

// SetSymbolPaths records the paths committed by symbol; nil-safe for a commit
// with no private index.
func (o *OnlyIndex) SetSymbolPaths(paths map[string]bool) {
	if o != nil {
		o.SymbolPaths = paths
	}
}

// NewOnlyIndex seeds a private index from HEAD's tree, or the empty tree on
// an unborn branch. Callers hold LockCommits across it and the commit, so
// HEAD cannot move under another rgit. Close removes the file.
func (r *Repo) NewOnlyIndex(ctx context.Context) (*OnlyIndex, error) {
	// One rev-parse answers both lines; an unborn branch fails it and takes
	// the two-step path.
	commit, tree := "", ""
	if out, err := r.checked(ctx, "rev-parse", "HEAD", "HEAD^{tree}"); err == nil {
		if lines := strings.Fields(string(out)); len(lines) == 2 {
			commit, tree = lines[0], lines[1]
		}
	}
	if commit == "" {
		var err error
		if commit, _, err = r.RevParseVerify(ctx, "HEAD"); err != nil {
			return nil, err
		}
		if commit == "" {
			tree, err = r.EmptyTree(ctx)
		} else {
			tree, err = r.checkedLine(ctx, "rev-parse", "--verify", commit+"^{tree}")
		}
		if err != nil {
			return nil, err
		}
	}
	sweepStaleOnlyDirs()
	dir, err := os.MkdirTemp(os.TempDir(), "rgit-only-*")
	if err != nil {
		return nil, err
	}
	o := &OnlyIndex{Path: filepath.Join(dir, "index"), BaseCommit: commit, BaseTree: tree, parent: r}
	if o.live, err = os.OpenFile(filepath.Clean(filepath.Join(dir, onlyLiveLock)), os.O_CREATE|os.O_RDWR, 0o600); err == nil {
		err = lockFile(o.live)
	}
	if err != nil {
		o.Close()
		return nil, err
	}
	o.Repo = r.WithIndexFile(o.Path)
	r.headLive.Store(commit != "")
	// A one-tree read-tree -m over a copy of the real index keeps its stat
	// data wherever the entry matches the tree, as git's own --only does;
	// without it git commit's refresh rehashes every tracked file. An index
	// read-tree -m refuses (unmerged entries) falls back to a bare read.
	if r.copyIndexTo(ctx, dir) == nil {
		if _, err := o.Repo.checked(ctx, "read-tree", "-m", tree); err == nil {
			return o, nil
		}
		_ = os.Remove(o.Path)
	}
	if _, err := o.Repo.checked(ctx, "read-tree", tree); err != nil {
		o.Close()
		return nil, err
	}
	return o, nil
}

// staleOnlyAge is how long a private-index directory may sit before it counts
// as left by a killed run; no commit's hooks run that long.
const staleOnlyAge = time.Hour

const onlyLiveLock = "live.lock"

// onlyDirLive reports whether a running commit holds dir's lock.
func onlyDirLive(dir string) bool {
	f, err := os.OpenFile(filepath.Clean(filepath.Join(dir, onlyLiveLock)), os.O_RDWR, 0)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	return lockFile(f) != nil
}

// sweepStaleOnlyDirs removes rgit-only-* and rgit-merge-* directories in
// the system temp dir that a killed commit never closed.
func sweepStaleOnlyDirs() {
	tmp := os.TempDir()
	entries, _ := os.ReadDir(tmp)
	for _, e := range entries {
		if !e.IsDir() || (!strings.HasPrefix(e.Name(), "rgit-only-") && !strings.HasPrefix(e.Name(), "rgit-merge-")) {
			continue
		}
		if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > staleOnlyAge {
			if dir := filepath.Join(tmp, e.Name()); !onlyDirLive(dir) {
				_ = os.RemoveAll(dir)
			}
		}
	}
}

// Close removes the private index.
func (o *OnlyIndex) Close() {
	if o.parent != nil {
		o.parent.headLive.Store(false)
	}
	if o.live != nil {
		_ = o.live.Close()
	}
	_ = os.RemoveAll(filepath.Dir(o.Path))
}

// copyIndexTo byte-copies r's index file to dir/index, keeping its mtime:
// git trusts an entry's stat only when it is older than the index file
// itself, so a copy stamped now would read a same-second edit as clean.
func (r *Repo) copyIndexTo(ctx context.Context, dir string) error {
	src, err := r.indexPath(ctx)
	if err != nil {
		return err
	}
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(filepath.Clean(src))
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if err := root.WriteFile("index", data, 0o600); err != nil {
		return err
	}
	return root.Chtimes("index", time.Time{}, info.ModTime())
}

// indexPath is the index file r's git invocations use, GIT_INDEX_FILE
// included.
func (r *Repo) indexPath(ctx context.Context) (string, error) {
	return r.GitPath(ctx, "index")
}

// GitPath is the absolute path git resolves name to inside r's git directory
// (hooks, an index that GIT_INDEX_FILE redirects, a linked worktree's own files).
func (r *Repo) GitPath(ctx context.Context, name string) (string, error) {
	// git rejects an empty GIT_INDEX_FILE here though it treats it as unset elsewhere.
	if slices.Contains(r.env, "GIT_INDEX_FILE=") {
		r = &Repo{root: r.root, env: slices.DeleteFunc(slices.Clone(r.env), func(e string) bool { return e == "GIT_INDEX_FILE=" })}
	}
	return r.checkedLine(ctx, "rev-parse", "--path-format=absolute", "--git-path", name)
}

// AbsoluteGitDir is the repository's git directory as an absolute path.
func (r *Repo) AbsoluteGitDir(ctx context.Context) (string, error) {
	return r.checkedLine(ctx, "rev-parse", "--absolute-git-dir")
}

// LsFilesStageZ is the raw `ls-files -s -z` listing of r's index.
func (r *Repo) LsFilesStageZ(ctx context.Context) ([]byte, error) {
	return r.checked(ctx, "ls-files", "-s", "-z")
}

// UntrackedFiles lists the untracked, non-ignored paths of the whole worktree.
func (r *Repo) UntrackedFiles(ctx context.Context) ([]string, error) {
	out, err := r.checked(ctx, "ls-files", "--others", "--exclude-standard", "-z", "--full-name", ":/")
	if err != nil {
		return nil, err
	}
	return strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00"), nil
}

// UpdateIndexInfo applies NUL-terminated `<mode> <sha> <stage>\t<path>`
// records from info to r's index.
func (r *Repo) UpdateIndexInfo(ctx context.Context, info io.Reader) error {
	_, err := r.checkedStdin(ctx, info, "update-index", "-z", "--index-info")
	return err
}

// LockCommits serializes rgit's --only commits in one worktree: each builds
// on the HEAD it read, and git's own ref check would only reject, not
// rebase, a commit that raced another. The lock is an OS file lock, so a
// crashed holder releases it. Writers other than rgit are not held off;
// Commit detects one that moved HEAD in between.
func (r *Repo) LockCommits(ctx context.Context) (unlock func(), err error) {
	return r.lockCommits(ctx, os.Stderr, commitLockNoticeAfter)
}

// commitLockNoticeAfter is how long LockCommits waits before it says so.
var commitLockNoticeAfter = 2 * time.Second

// lockCommits waits without a timeout, but says so on notice once the wait
// passes after, naming the holder's pid, so a hung hook in one session does
// not stall the others in silence.
func (r *Repo) lockCommits(ctx context.Context, notice io.Writer, after time.Duration) (unlock func(), err error) {
	gitDir, err := r.AbsoluteGitDir(ctx)
	if err != nil {
		return nil, err
	}
	unlock, err = lockNamed(ctx, gitDir, "rgit-commit.lock", "commit", notice, after)
	if err != nil {
		return nil, err
	}
	if index, err := r.indexPath(ctx); err == nil {
		sweepTempIndexes(index, gitDir)
	}
	return unlock, nil
}

// Older temp names have no PID; only sweep them in this git dir when no
// other index lock could belong to a writer using it from another git dir.
func sweepTempIndexes(index, gitDir string) {
	dir := filepath.Dir(index)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	legacySafe := dir == gitDir
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".lock") && entry.Name() != "rgit-commit.lock" {
			legacySafe = false
		}
	}
	for _, entry := range entries {
		name := entry.Name()
		if !entry.Type().IsRegular() || !strings.HasPrefix(name, "rgit-index-") || filepath.Join(dir, name) == index {
			continue
		}
		rest := strings.TrimPrefix(name, "rgit-index-")
		if after, ok := strings.CutPrefix(rest, "p"); ok {
			pidText, _, found := strings.Cut(after, "-")
			pid, err := strconv.Atoi(pidText)
			if !found || err != nil || pid <= 0 || runtime.GOOS == "windows" {
				continue
			}
			process, err := os.FindProcess(pid)
			if err != nil || !errors.Is(process.Signal(syscall.Signal(0)), syscall.ESRCH) {
				continue
			}
		} else if !legacySafe {
			continue
		}
		_ = os.Remove(filepath.Join(dir, name))
	}
}

// LockLandWithNotice serializes `rgit land` per repository: the lock lives in the common git dir, so
// every worktree of one repo shares it, and waits like LockCommits. The caller picks the waiting
// notice's writer and delay.
func (r *Repo) LockLandWithNotice(ctx context.Context, notice io.Writer, after time.Duration) (unlock func(), err error) {
	common, err := r.checkedLine(ctx, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return nil, err
	}
	return lockNamed(ctx, common, "rgit-land.lock", "land", notice, after)
}

func lockNamed(ctx context.Context, gitDir, name, what string, notice io.Writer, after time.Duration) (unlock func(), err error) {
	root, err := os.OpenRoot(gitDir)
	if err != nil {
		return nil, err
	}
	f, err := root.OpenFile(name, os.O_CREATE|os.O_RDWR, 0o600)
	_ = root.Close()
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(after)
	noticed := false
	for {
		err = lockFile(f)
		if err == nil {
			break
		}
		if !lockBusy(err) {
			_ = f.Close()
			return nil, err
		}
		if !noticed && !time.Now().Before(deadline) {
			holder, _ := os.ReadFile(filepath.Clean(filepath.Join(gitDir, name)))
			msg := "rgit: waiting for the " + what + " lock held by another rgit " + what
			if pid := strings.TrimSpace(string(holder)); pid != "" {
				msg += " (pid " + pid + ")"
			}
			_, _ = fmt.Fprintln(notice, msg)
			noticed = true
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
	// Advisory only: lets a waiter name the holder.
	if f.Truncate(0) == nil {
		_, _ = f.WriteAt([]byte(strconv.Itoa(os.Getpid())), 0)
	}
	return func() { _ = f.Close() }, nil
}

// Commit runs `git commit` with opts translated to flags and returns its
// output. The caller is expected to relay that to the user: git prints the
// branch, the new SHA, and the changed/insertion/deletion counts, and
// swallowing it forces the caller to run `git show` afterwards to learn
// what just happened. Hook output arrives on Stderr and matters for the
// same reason.
//
// A non-zero exit — including a hook rejection — is reported as a
// *GitError; Commit itself does not roll staging back — the caller restores
// the index to its pre-commit snapshot on failure (see SnapshotIndex/Restore
// in internal/synth/stage.go and the hook bullet in docs/USAGE.md).
func (r *Repo) Commit(ctx context.Context, opts CommitOptions) (Result, error) {
	args := opts.args()
	var stdin io.Reader
	if opts.MessageFile == "-" {
		stdin = bytes.NewReader(opts.StdinMessage)
	}

	commitRepo := r
	runArgs := args
	if opts.Only != nil {
		if err := r.checkOnlyHead(ctx, opts); err != nil {
			return Result{}, err
		}
		hooksPath, userHooks, err := opts.Only.installGuardHooks(ctx, r)
		if err != nil {
			return Result{}, err
		}
		beforeOnlyCommit()
		commitRepo = opts.Only.guarded(userHooks)
		runArgs = append([]string{"-c", "core.hooksPath=" + hooksPath}, args...)
	}
	res, err := commitRepo.run(ctx, stdin, runArgs...)
	if err != nil {
		return Result{}, err
	}
	if opts.Only != nil {
		afterOnlyGitCommit()
	}
	if res.ExitCode != 0 {
		if opts.Only != nil {
			// A signal kills git after the commit landed (a slow post-commit hook), and
			// the real index must still be synced.
			detached := context.WithoutCancel(ctx)
			if moved := r.checkOnlyHead(detached, opts); moved != nil {
				if !r.onlyLanded(detached, commitRepo, opts) {
					return res, moved
				}
				if err := r.finishOnlyCommit(detached, commitRepo, opts); err != nil {
					return res, err
				}
				return res, fmt.Errorf("gitx: commit landed, index updated: %w", gitError(args, res))
			}
		}
		return res, gitError(args, res)
	}
	if opts.Only == nil {
		return res, nil
	}
	return res, r.finishOnlyCommit(context.WithoutCancel(ctx), commitRepo, opts)
}

// args translates o into `git commit` arguments.
func (opts CommitOptions) args() []string {
	args := []string{"commit"}
	for _, m := range opts.Messages {
		args = append(args, "-m", m)
	}
	if opts.MessageFile != "" {
		args = append(args, "-F", opts.MessageFile)
	}
	if opts.ReuseMessage != "" {
		args = append(args, "--reuse-message="+opts.ReuseMessage)
	}
	if opts.Fixup != "" {
		args = append(args, "--fixup="+opts.Fixup)
	}
	if opts.Squash != "" {
		args = append(args, "--squash="+opts.Squash)
	}
	if opts.Signoff {
		args = append(args, "--signoff")
	}
	if opts.NoSignoff {
		args = append(args, "--no-signoff")
	}
	if opts.Cleanup != "" {
		args = append(args, "--cleanup="+opts.Cleanup)
	}
	if opts.AllowEmptyMessage {
		args = append(args, "--allow-empty-message")
	}
	for _, t := range opts.Trailers {
		args = append(args, "--trailer", t)
	}
	if opts.Amend {
		args = append(args, "--amend")
	}
	if opts.NoEdit {
		args = append(args, "--no-edit")
	}
	if opts.Author != "" {
		args = append(args, "--author="+opts.Author)
	}
	if opts.Date != "" {
		args = append(args, "--date="+opts.Date)
	}
	if opts.ResetAuthor {
		args = append(args, "--reset-author")
	}
	if opts.GPGSign {
		if opts.GPGSignKeyID != "" {
			args = append(args, "--gpg-sign="+opts.GPGSignKeyID)
		} else {
			args = append(args, "--gpg-sign")
		}
	}
	if opts.NoGPGSign {
		args = append(args, "--no-gpg-sign")
	}
	if opts.AllowEmpty {
		args = append(args, "--allow-empty")
	}
	if opts.NoVerify {
		args = append(args, "--no-verify")
	}
	return args
}

// beforeOnlyCommit is a test seam: it runs between checkOnlyHead and git
// commit starting.
var beforeOnlyCommit = func() {}

// afterOnlyGitCommit is a test seam: it runs right after git commit returns
// for a --only commit, before the real index is synced to what it committed.
var afterOnlyGitCommit = func() {}

// onlyGuardHook is the reference-transaction hook written into a --only
// commit's private hooksPath. git commit reads HEAD before running any hook
// and passes that value as the update's expected old value, then fails the
// update if HEAD moved since; the guard closes the remaining gap by refusing
// an expected old value other than the private index's base. The first HEAD
// update that matches arms the marker and disarms the guard, so a post-commit
// hook that moves HEAD itself is left alone. A user reference-transaction
// hook still runs, with its stdin replayed from the copy this script saved.
// File hooks exist since git 2.28; finishOnlyCommit falls back to
// checkOnlyBase if this never armed the marker.
const onlyGuardHook = `#!/bin/sh
in="${RGIT_ONLY_GUARD}.in"
cat > "$in"
if [ "$1" = preparing ] && [ ! -e "$RGIT_ONLY_GUARD" ]; then
	awk '$3 == "HEAD" { if ($1 == ENVIRON["RGIT_ONLY_BASE"]) ok = 1; else bad = 1 }
	END { if (bad) exit 1; if (ok) printf "" > ENVIRON["RGIT_ONLY_GUARD"] }' "$in" || exit 1
fi
user="${RGIT_USER_HOOKS}/reference-transaction"
if [ -x "$user" ]; then
	exec "$user" "$@" < "$in"
fi
`

// hookRunnable reports whether git would run the hook file. Windows has no
// executable bit (os.Stat never reports one), and git for Windows runs any
// regular hook file through its own sh.
func hookRunnable(info os.FileInfo, goos string) bool {
	if goos == "windows" {
		return info.Mode().IsRegular()
	}
	return info.Mode()&0o111 != 0
}

// installGuardHooks writes onlyGuardHook into a private hooks directory and
// wraps every other executable user hook so core.hooksPath does not skip them.
func (o *OnlyIndex) installGuardHooks(ctx context.Context, repo *Repo) (hooksPath, userHooks string, err error) {
	hooksPath = filepath.Join(filepath.Dir(o.Path), "hooks")
	if err := os.Mkdir(hooksPath, 0o700); err != nil {
		return "", "", err
	}
	userHooks, err = repo.hooksDir(ctx)
	if err != nil {
		return "", "", err
	}
	entries, err := os.ReadDir(userHooks)
	if err != nil && !os.IsNotExist(err) {
		return "", "", err
	}
	for _, e := range entries {
		name := e.Name()
		if name == "reference-transaction" || strings.HasSuffix(name, ".sample") || e.IsDir() {
			continue
		}
		// A wrapper, not a symlink: a hook that finds its siblings through $0 must see its real path.
		if info, err := os.Stat(filepath.Join(userHooks, name)); err != nil || !hookRunnable(info, runtime.GOOS) {
			continue
		}
		wrapper := "#!/bin/sh\nexec " + ShellQuote(filepath.Join(userHooks, name)) + " \"$@\"\n"
		if err := os.WriteFile(filepath.Join(hooksPath, name), []byte(wrapper), 0o700); err != nil { //nolint:gosec // git runs hooks only when executable
			return "", "", err
		}
	}
	hookPath := filepath.Join(hooksPath, "reference-transaction")
	if err := os.WriteFile(hookPath, []byte(onlyGuardHook), 0o600); err != nil {
		return "", "", err
	}
	info, err := os.Stat(hookPath)
	if err != nil {
		return "", "", err
	}
	if err := os.Chmod(hookPath, info.Mode()|0o100); err != nil {
		return "", "", err
	}
	return hooksPath, userHooks, nil
}

func (r *Repo) hooksDir(ctx context.Context) (string, error) {
	return r.GitPath(ctx, "hooks")
}

// guarded is o.Repo with onlyGuardHook's inputs in its environment.
func (o *OnlyIndex) guarded(userHooks string) *Repo {
	base := o.BaseCommit
	if base == "" {
		base = strings.Repeat("0", len(o.BaseTree))
	}
	env := withEnv(o.Repo.env, "RGIT_ONLY_BASE", base)
	env = withEnv(env, "RGIT_ONLY_GUARD", filepath.ToSlash(o.guardMarker()))
	env = withEnv(env, "RGIT_USER_HOOKS", filepath.ToSlash(userHooks))
	return &Repo{root: o.Repo.root, env: env}
}

func (o *OnlyIndex) guardMarker() string { return filepath.Join(filepath.Dir(o.Path), "guarded") }

// checkOnlyHead refuses git commit when HEAD is no longer the commit the
// private index was seeded from, and names a refused commit's cause after
// git exits non-zero.
func (r *Repo) checkOnlyHead(ctx context.Context, opts CommitOptions) error {
	head, _, err := r.RevParseVerify(ctx, "HEAD")
	if err != nil {
		return err
	}
	if head == opts.Only.BaseCommit {
		return nil
	}
	base := opts.Only.BaseCommit
	if base == "" {
		base = "an unborn branch"
	}
	if opts.Amend {
		return fmt.Errorf("gitx: HEAD moved while amending %s: HEAD is now %s; nothing was committed, retry", base, head)
	}
	return fmt.Errorf("gitx: HEAD moved from %s to %s while committing; nothing was committed, retry", base, head)
}

// finishOnlyCommit checks that HEAD did not move under a --only commit and
// brings the real index in line with what the private index committed.
func (r *Repo) finishOnlyCommit(ctx context.Context, commitRepo *Repo, opts CommitOptions) error {
	if _, err := os.Stat(opts.Only.guardMarker()); err != nil && opts.Only.BaseCommit != "" {
		if err := r.checkOnlyBase(ctx, opts); err != nil {
			return err
		}
	}
	if err := r.syncCommittedEntries(ctx, commitRepo, opts.Only.BaseTree, opts.Only.SymbolPaths); err != nil {
		return fmt.Errorf("gitx: commit landed, but updating the index for its paths failed: %w; the index now stages its reversal, run: %s", err, r.resetHint(ctx))
	}
	return nil
}

// onlyLanded reports whether HEAD is the commit git made from the private index,
// not a foreign writer's: it sits on the seeded base and holds the private tree.
func (r *Repo) onlyLanded(ctx context.Context, commitRepo *Repo, opts CommitOptions) bool {
	if r.checkOnlyBase(ctx, opts) != nil {
		return false
	}
	private, err := commitRepo.checkedLine(ctx, "write-tree")
	if err != nil {
		return false
	}
	head, err := r.checkedLine(ctx, "rev-parse", "--verify", "HEAD^{tree}")
	return err == nil && head == private
}

// resetHint is the exact command that restores the index for the paths HEAD's commit touched.
func (r *Repo) resetHint(ctx context.Context) string {
	out, err := r.checked(ctx, "diff-tree", "--no-commit-id", "--name-only", "-r", "-z", "--root", "HEAD")
	if err != nil {
		return "git reset"
	}
	return resetCommand(out)
}

// resetCommand renders the reset for diff-tree -z output; no paths means a plain reset.
func resetCommand(out []byte) string {
	names := SplitNUL(out)
	if len(names) == 0 {
		return "git reset"
	}
	quoted := make([]string, len(names))
	for i, name := range names {
		quoted[i] = ShellQuote(name)
	}
	return "git reset -- " + strings.Join(quoted, " ")
}

// ShellQuote single-quotes s for a POSIX shell, escaping embedded quotes.
func ShellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// checkOnlyBase is the after-the-fact check when onlyGuardHook never armed
// its marker: it verifies the private index was built on the commit git
// actually acted on. git takes that commit from HEAD when it starts, never
// from the tree the private index was seeded with, so a writer landing in
// between leaves a commit whose tree undoes that writer's work. Under
// --amend the foreign commit is the one replaced: the branch ends up carrying
// the private index's tree, the writer's content is reverted, and its commit
// is unreachable.
//
// The base's parent identifies the commit in both shapes: a plain commit
// lands on top of the base (HEAD^1 must be the base itself), and an amend
// replaces the base (the replacement's HEAD^1 must still be the base's own
// parent). A root base has no parent, so the only matching answer is a HEAD
// that has none either.
func (r *Repo) checkOnlyBase(ctx context.Context, opts CommitOptions) error {
	if !opts.Amend {
		parent, err := r.checkedLine(ctx, "rev-parse", "--verify", "HEAD^1")
		if err != nil {
			return err
		}
		if parent != opts.Only.BaseCommit {
			return fmt.Errorf("gitx: HEAD moved from %s to %s while committing; HEAD's tree was built on %s and may undo %s's changes", opts.Only.BaseCommit, parent, opts.Only.BaseCommit, parent)
		}
		return nil
	}

	baseParent, baseHasParent, err := r.optionalLine(ctx, "rev-parse", "--verify", "--quiet", opts.Only.BaseCommit+"^1")
	if err != nil {
		return err
	}
	parent, hasParent, err := r.optionalLine(ctx, "rev-parse", "--verify", "--quiet", "HEAD^1")
	if err != nil {
		return err
	}
	if hasParent == baseHasParent && parent == baseParent {
		return nil
	}
	return fmt.Errorf("gitx: HEAD moved while amending %s: the amended commit's parent is %q, but %s's parent is %q, so its tree may undo another commit's changes", opts.Only.BaseCommit, parent, opts.Only.BaseCommit, baseParent)
}

// syncCommittedEntries copies into the real index each path the --only
// commit changed from baseTree whose real entry disagrees with it, the way
// `git commit --only` leaves the index matching HEAD for those paths; that
// includes anything a pre-commit hook staged into the private index.
// Writing only disagreeing entries leaves unrelated staged work alone.
func (r *Repo) syncCommittedEntries(ctx context.Context, committed *Repo, baseTree string, symbolPaths map[string]bool) error {
	changed, err := committed.cachedEntries(ctx, baseTree)
	if err != nil {
		return err
	}
	current, err := r.cachedEntries(ctx, baseTree)
	if err != nil {
		return err
	}
	for path, entry := range current {
		if changed[path] == entry {
			delete(changed, path)
			continue
		}
		if !symbolPaths[path] {
			continue
		}
		// Work already staged in the same file stays: replay the commit's change onto it.
		if merged, ok := r.mergeStagedBlob(ctx, baseTree, path, entry, changed[path]); ok {
			changed[path] = merged
		}
	}
	return r.writeEntries(ctx, changed)
}

// mergeStagedBlob three-way merges the committed blob into the real index's staged blob of path, with
// baseTree's blob as the common ancestor. ok is false when either side is a deletion, the path is new,
// or the changes overlap; the caller then takes the committed entry.
func (r *Repo) mergeStagedBlob(ctx context.Context, baseTree, path string, staged, committed indexEntry) (merged indexEntry, ok bool) {
	zero := func(e indexEntry) bool { return strings.Trim(e.mode, "0") == "" }
	if zero(staged) || zero(committed) {
		return indexEntry{}, false
	}
	base := baseTree + ":" + path
	if strings.ContainsAny(path, "\n\x00") {
		// Not expressible on a --batch line; its object name is.
		var err error
		if base, err = r.checkedLine(ctx, "rev-parse", "--verify", "--quiet", base); err != nil {
			return indexEntry{}, false
		}
	}
	selectors := []string{staged.sha, base, committed.sha}
	blobs, err := r.batchCatFile(ctx, selectors, true)
	if err != nil {
		return indexEntry{}, false
	}
	dir, err := os.MkdirTemp("", "rgit-merge-")
	if err != nil {
		return indexEntry{}, false
	}
	defer func() { _ = os.RemoveAll(dir) }()
	var files [3]string
	for i, blob := range blobs {
		if blob.TooLarge {
			// Same overlap-fail path: the caller keeps the committed entry.
			return indexEntry{}, false
		}
		content := blob.Content
		if !blob.Exists {
			// --batch does not fetch from a promisor remote; this does, and
			// still fails for an object that is no blob.
			if content, err = r.checked(ctx, "cat-file", "blob", selectors[i]); err != nil || len(content) > BatchCatFileMaxBlob {
				return indexEntry{}, false
			}
		}
		files[i] = filepath.Join(dir, strconv.Itoa(i))
		if os.WriteFile(files[i], content, 0o600) != nil {
			return indexEntry{}, false
		}
	}
	out, err := r.checked(ctx, "merge-file", "-p", files[0], files[1], files[2])
	if err != nil {
		return indexEntry{}, false
	}
	sha, err := r.HashObject(ctx, path, out)
	if err != nil {
		return indexEntry{}, false
	}
	return indexEntry{mode: committed.mode, sha: sha}, true
}

// writeEntries applies entries to r's index in one update-index call. A
// deletion carries mode 000000, which --index-info reads as remove.
func (r *Repo) writeEntries(ctx context.Context, entries map[string]indexEntry) error {
	if len(entries) == 0 {
		return nil
	}
	var info bytes.Buffer
	for path, entry := range entries {
		fmt.Fprintf(&info, "%s %s\t%s\x00", entry.mode, entry.sha, path)
	}
	// A sibling git process (a status refresh) holds index.lock for
	// milliseconds; giving up after a --only commit landed would leave the
	// real index staging that commit's reversal. update-index is atomic, so a
	// retry never applies half an earlier attempt.
	index, err := r.indexPath(ctx)
	if err != nil {
		return err
	}
	lock := index + ".lock"
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, err := r.checkedStdin(ctx, bytes.NewReader(info.Bytes()), "update-index", "-z", "--index-info")
		if err == nil || !time.Now().Before(deadline) || !lockContention(err, lock) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// lockContention reports whether err is git failing on lock: the lock file
// is still there, or git's message names it (the holder may have released it
// since). The path is matched rather than the message, which git translates.
func lockContention(err error, lock string) bool {
	if _, statErr := os.Stat(lock); statErr == nil {
		return true
	}
	gitErr, ok := errors.AsType[*GitError](err)
	return ok && bytes.Contains(gitErr.Stderr, []byte(filepath.ToSlash(lock)))
}

type indexEntry struct{ mode, sha string }

// cachedEntries maps every path whose index entry differs from tree to the
// index side of `git diff-index --cached --raw`, limited to pathspecs when
// any are given.
func (r *Repo) cachedEntries(ctx context.Context, tree string, pathspecs ...string) (map[string]indexEntry, error) {
	args := []string{"diff-index", "--cached", "--no-renames", "-z", tree}
	if len(pathspecs) > 0 {
		args = append(append(args, "--"), pathspecs...)
	}
	out, err := r.checked(ctx, args...)
	if err != nil {
		return nil, err
	}
	entries := map[string]indexEntry{}
	if len(out) == 0 {
		return entries, nil
	}
	fields := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	if len(fields)%2 != 0 {
		return nil, fmt.Errorf("gitx: malformed diff-index output %q", out)
	}
	for i := 0; i < len(fields); i += 2 {
		meta := strings.Fields(strings.TrimPrefix(fields[i], ":"))
		if len(meta) != 5 {
			return nil, fmt.Errorf("gitx: malformed diff-index record %q", fields[i])
		}
		entries[fields[i+1]] = indexEntry{mode: meta[1], sha: meta[3]}
	}
	return entries, nil
}

func withEnv(env []string, key, value string) []string {
	prefix := key + "="
	result := make([]string, 0, len(env)+1)
	for _, item := range env {
		if !strings.HasPrefix(item, prefix) {
			result = append(result, item)
		}
	}
	return append(result, prefix+value)
}

// Upstream reports the current branch's upstream tracking ref's own name
// (e.g. "origin/main"), or ok=false when none is configured. Like MergeBase
// and CheckIgnore, "no upstream configured" is a normal negative answer --
// the default state of a newly created branch -- not a failure, so this
// goes through optionalLine rather than turning it into a *GitError.
func (r *Repo) Upstream(ctx context.Context) (name string, ok bool, err error) {
	return r.optionalLine(ctx, "rev-parse", "--abbrev-ref", "--symbolic-full-name", "@{u}")
}

// AheadBehind reports how many commits the current branch is ahead of and
// behind its upstream, via `git rev-list --left-right --count HEAD...@{u}`.
// Callers check Upstream first -- with no upstream configured, `@{u}`
// fails to resolve and this returns a *GitError like any other bad
// revision, the same as every other rev-parse-backed query in this file.
func (r *Repo) AheadBehind(ctx context.Context) (ahead, behind int, err error) {
	line, err := r.checkedLine(ctx, "rev-list", "--left-right", "--count", "HEAD...@{u}")
	if err != nil {
		return 0, 0, err
	}
	return ParseAheadBehind(line)
}

// ParseAheadBehind parses `rev-list --left-right --count` output: two counts.
func ParseAheadBehind(line string) (ahead, behind int, err error) {
	fields := strings.Fields(line)
	if len(fields) != 2 {
		return 0, 0, fmt.Errorf("gitx: malformed rev-list --left-right --count output %q", line)
	}
	ahead, aerr := strconv.Atoi(fields[0])
	behind, berr := strconv.Atoi(fields[1])
	if aerr != nil || berr != nil {
		return 0, 0, fmt.Errorf("gitx: malformed rev-list --left-right --count output %q", line)
	}
	return ahead, behind, nil
}

// DirtyPaths lists every path with staged, unstaged or untracked
// (non-ignored) changes via `git status --porcelain=v1 -z`. Untracked
// directories are expanded to files so callers see names, not folders.
func (r *Repo) DirtyPaths(ctx context.Context) ([]string, error) {
	out, err := r.checked(ctx, "status", "--porcelain=v1", "-z", "--untracked-files=all")
	if err != nil {
		return nil, err
	}
	return StatusPaths(string(out)), nil
}

// StatusPaths lists the paths in `git status --porcelain=v1 -z` output: real names, a rename as its destination.
func StatusPaths(status string) []string {
	var paths []string
	fields := strings.Split(status, "\x00")
	for i := 0; i < len(fields); i++ {
		f := fields[i]
		if len(f) < 4 {
			continue
		}
		paths = append(paths, f[3:])
		// A rename or copy entry is followed by its source path as its own field.
		if f[0] == 'R' || f[0] == 'C' || f[1] == 'R' || f[1] == 'C' {
			i++
		}
	}
	return paths
}

// LsFilesOthers lists untracked files via `git ls-files --others
// --exclude-standard -z`, NUL-terminated so no path-quoting rules apply.
// extra is appended after the flags, for pathspec scoping (`-- <pathspec>`).
func (r *Repo) LsFilesOthers(ctx context.Context, extra ...string) ([]string, error) {
	out, err := r.checked(ctx, append([]string{"ls-files", "--others", "--exclude-standard", "-z"}, extra...)...)
	if err != nil {
		return nil, err
	}
	return SplitNUL(out), nil
}

// LsFilesTracked lists every tracked file via `git ls-files -z`,
// NUL-terminated so no path-quoting rules apply. extra is appended after
// the flags, for pathspec scoping (`-- <pathspec>`).
func (r *Repo) LsFilesTracked(ctx context.Context, extra ...string) ([]string, error) {
	out, err := r.checked(ctx, append([]string{"ls-files", "-z"}, extra...)...)
	if err != nil {
		return nil, err
	}
	return SplitNUL(out), nil
}

// LiteralPathspec returns spec as ":(literal)"+spec when it holds glob
// characters yet names a path that exists in the worktree, the index or HEAD, so
// app/[id]/page.tsx is not also read as a pattern over its siblings. A path
// that exists only in one of revs (a range's endpoints) counts too. Any
// other spec (magic, no glob characters, a real pattern) comes back as given.
func (r *Repo) LiteralPathspec(ctx context.Context, spec string, revs ...string) string {
	if strings.HasPrefix(spec, ":") || !strings.ContainsAny(spec, "*?[\\") {
		return spec
	}
	if _, err := os.Lstat(filepath.Join(r.root, spec)); err == nil {
		return ":(literal)" + spec
	}
	if tracked, err := r.LsFilesTracked(ctx, "--", ":(literal)"+spec); err == nil && len(tracked) > 0 {
		return ":(literal)" + spec
	}
	for _, rev := range append([]string{"HEAD"}, revs...) {
		if res, err := r.run(ctx, nil, "cat-file", "-e", rev+":"+spec); err == nil && res.ExitCode == 0 {
			return ":(literal)" + spec
		}
	}
	return spec
}

// LsFilesTrackedAndOthers lists the files `git add <pathspec>` would stage:
// the tracked entries the pathspec selects plus the untracked,
// non-ignored ones, which is the pair `git add` itself expands. It exists
// so a caller can tell whether a pathspec reaches a given file without
// reimplementing git's pathspec matching.
func (r *Repo) LsFilesTrackedAndOthers(ctx context.Context, pathspec string) ([]string, error) {
	out, err := r.checked(ctx, "ls-files", "-z", "--cached", "--others", "--exclude-standard", "--", r.LiteralPathspec(ctx, pathspec))
	if err != nil {
		return nil, err
	}
	return SplitNUL(out), nil
}

// CleansCRLF reports whether git's clean conversion turns path's CRLF line
// endings into LF when content (the worktree bytes) is added, the way git
// diff sees a worktree file: the text attribute forces it, text=auto or an
// unset attribute under core.autocrlf true/input converts unless the index
// copy already holds a CRLF. The caller rules out binary content, which
// text=auto never converts. An untracked path is reported as unconverted.
func (r *Repo) CleansCRLF(ctx context.Context, path string) (bool, error) {
	out, err := r.checked(ctx, "ls-files", "--eol", "-z", "--", ":(literal)"+path)
	if err != nil {
		return false, err
	}
	info, _, ok := strings.Cut(string(out), "\t")
	if !ok {
		return false, nil
	}
	_, attr, _ := strings.Cut(info, "attr/")
	attr = strings.TrimSpace(attr)
	switch {
	case attr == "-text":
		return false, nil
	case attr == "text" || strings.HasPrefix(attr, "text "):
		return true, nil
	case attr == "":
		r.autocrlfOnce.Do(func() {
			r.autocrlf, _, r.autocrlfErr = r.optionalLine(ctx, "config", "--get", "core.autocrlf")
		})
		if r.autocrlfErr != nil {
			return false, r.autocrlfErr
		}
		if r.autocrlf != "input" && r.autocrlf != "true" {
			return false, nil
		}
	}
	index := strings.Fields(info)[0]
	return index != "i/crlf" && index != "i/mixed", nil
}

// LsFilesStage reads path's index-stage-0 mode via `git ls-files --stage`.
// found is false when path is simply not in the index — the normal case
// for a file that is untracked or staged-deleted, not a failure.
func (r *Repo) LsFilesStage(ctx context.Context, path string) (mode string, found bool, err error) {
	return r.lsFilesStage(ctx, ":(literal)"+path)
}

// LsFilesStageFold is LsFilesStage matching path case-insensitively, for a
// core.ignorecase checkout whose index spells the name differently.
func (r *Repo) LsFilesStageFold(ctx context.Context, path string) (mode string, found bool, err error) {
	return r.lsFilesStage(ctx, ":(literal,icase)"+path)
}

func (r *Repo) lsFilesStage(ctx context.Context, spec string) (mode string, found bool, err error) {
	out, err := r.checked(ctx, "ls-files", "--stage", "--", spec)
	if err != nil {
		return "", false, err
	}
	trimmed := strings.TrimRight(string(out), "\n")
	if trimmed == "" {
		return "", false, nil
	}
	for line := range strings.SplitSeq(trimmed, "\n") {
		before, _, ok := strings.Cut(line, "\t")
		if !ok {
			return "", false, fmt.Errorf("gitx: malformed ls-files --stage line %q", line)
		}
		fields := strings.Fields(before)
		if len(fields) != 3 {
			return "", false, fmt.Errorf("gitx: malformed ls-files --stage line %q", line)
		}
		if fields[2] == "0" {
			return fields[0], true, nil
		}
	}
	return "", false, nil
}

// FirstGitlink returns the first of paths that is itself a submodule entry
// (mode 160000) in the index, checked out or not, or "" if none is. Unlike
// LsFilesStage, a directory that merely contains a gitlink does not match.
func (r *Repo) FirstGitlink(ctx context.Context, paths []string) (string, error) {
	if len(paths) == 0 {
		return "", nil
	}
	args := []string{"ls-files", "--stage", "-z", "--"}
	for _, p := range paths {
		args = append(args, ":(literal)"+p)
	}
	out, err := r.checked(ctx, args...)
	if err != nil {
		return "", err
	}
	links := map[string]bool{}
	for rec := range strings.SplitSeq(string(out), "\x00") {
		if meta, name, ok := strings.Cut(rec, "\t"); ok && strings.HasPrefix(meta, "160000 ") {
			links[name] = true
		}
	}
	for _, p := range paths {
		if links[p] {
			return p, nil
		}
	}
	return "", nil
}

// Blame runs `git blame` on path, bounded to the 1-based, inclusive line
// range [start, end] via `-L`, plus any extra flags (e.g. "--porcelain")
// passed straight through. There is no "normal negative answer" of its own
// -- an invalid range or a path git cannot blame is a genuine failure -- so
// any non-zero exit is a *GitError like every other checked method.
func (r *Repo) Blame(ctx context.Context, path string, start, end int, extra ...string) ([]byte, error) {
	return r.blame(ctx, "", path, start, end, extra...)
}

// BlameRevision runs `git blame` against rev rather than the worktree, with
// the same bounded line range and pass-through flags as Blame.
func (r *Repo) BlameRevision(ctx context.Context, rev, path string, start, end int, extra ...string) ([]byte, error) {
	return r.blame(ctx, rev, path, start, end, extra...)
}

// blame and log pass --no-textconv first, so a caller can still opt back in:
// git enables a repository's diff.<driver>.textconv program on both, and
// rgit reports lines of the real bytes its extents were resolved against.
func (r *Repo) blame(ctx context.Context, rev, path string, start, end int, extra ...string) ([]byte, error) {
	args := append([]string{"blame", "--no-textconv", fmt.Sprintf("-L%d,%d", start, end)}, extra...)
	if rev != "" {
		args = append(args, rev)
	}
	args = append(args, "--", path)
	return r.checked(ctx, args...)
}

// LogLineRange runs `git log -L start,end:path`, bounded to the 1-based,
// inclusive line range [start, end] in path the same way Blame's `-L` is,
// plus any extra flags/args (e.g. "--no-patch", "--format=...") passed
// straight through. Git's own -L implementation re-derives the touched
// range at each ancestor commit by itself -- there is no per-commit extent
// for rgit to re-resolve on its own side. Like Blame, there is no "normal
// negative answer" of its own -- an invalid range or a path git cannot walk
// is a genuine failure -- so any non-zero exit is a *GitError.
//
// Unlike Blame, path cannot be moved after a "--" separator: measured
// directly (a temp repo, a path containing ':', `git log -L1,2:path --
// path`), `git log` refuses that shape outright --
// "fatal: -L<range>:<file> cannot be used with pathspec" -- so the range
// and the path are unavoidably one argument, joined by ':' with no escape
// for a literal ':' inside path. The git version this was measured against
// (2.55.0) happens to split on the first ':' after the numeric range and
// treats everything past it as the literal path verbatim, even one holding
// further colons -- but that splitting rule is documented nowhere, is free
// to differ across git versions or reimplementations, and a caller has no
// way to escape a path that sits on the wrong side of a future change to
// it. Rather than trust that undocumented behaviour indefinitely, a path
// containing ':' is refused up front, before it is ever embedded. A newline
// or NUL is refused for the same reason: both would sit inside the single
// -L argument with no escape, and a NUL would truncate the path at the
// syscall boundary.
func (r *Repo) LogLineRange(ctx context.Context, path string, start, end int, extra ...string) ([]byte, error) {
	var buf bytes.Buffer
	if err := r.LogLineRangeTo(ctx, &buf, path, start, end, extra...); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// LogLineRangeTo is LogLineRange with git's output streamed to w as git
// produces it, so a long -L history (especially -p) does not have to sit
// in one []byte first.
func (r *Repo) LogLineRangeTo(ctx context.Context, w io.Writer, path string, start, end int, extra ...string) error {
	if strings.ContainsAny(path, ":\n\x00") {
		return &LineRangePathError{Path: path}
	}
	args := append([]string{"log", "--no-textconv", fmt.Sprintf("-L%d,%d:%s", start, end, path)}, extra...)
	res, err := r.runTo(ctx, nil, w, args...)
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return gitError(args, res)
	}
	return nil
}

// LineRangePathError means LogLineRange refused a path containing ':' --
// see LogLineRange's own doc comment for why embedding it is not safe to
// rely on.
type LineRangePathError struct {
	Path string
}

func (e *LineRangePathError) Error() string {
	return fmt.Sprintf("gitx: %q: cannot be used with LogLineRange -- git log's own -L<range>:<path> argument joins the two with ':' and has no way to escape one inside path", e.Path)
}

// FindRename walks path's history backward from rev (via --follow, so
// renames are tracked) for the nearest commit whose own diff renamed it,
// used by `rgit log --follow-rename` to find each segment boundary without
// walking commit-by-commit itself -- git's own --follow already re-derives
// the rename chain, so there is nothing left for rgit to detect on its own
// side, the same delegation --follow-rename's own design record entry
// argues for.
//
// found is false when path was never renamed reaching back from rev (the
// common case, and the terminal one for any --follow-rename walk): commit
// and oldPath are then meaningless. When found, commit is the rename
// commit's own hash and oldPath is the name path carried immediately
// before it -- the caller resolves the anchor's extent against
// commit+"~1":oldPath to continue the walk one segment further back.
func (r *Repo) FindRename(ctx context.Context, rev, path string) (commit, oldPath string, found bool, err error) {
	out, err := r.checked(ctx, "log", "--follow", "--diff-filter=R", "--name-status", "-z", "--format=%H", "-1", rev, "--", ":(literal)"+path)
	if err != nil {
		return "", "", false, err
	}
	// -z NUL-separates every field and leaves non-ASCII paths unquoted.
	var fields []string
	for f := range strings.SplitSeq(string(out), "\x00") {
		if f = strings.Trim(f, "\n"); f != "" {
			fields = append(fields, f)
		}
	}
	if len(fields) != 4 || !strings.HasPrefix(fields[1], "R") {
		return "", "", false, nil
	}
	return fields[0], fields[2], true, nil
}

// Log runs `git log`, optionally bounded by --since/--until and a path
// filter, plus any extra flags/args (e.g. "--no-patch", "--format=...",
// "-n", "5")
// passed straight through -- rgit log's own time- and path-scoped shape
// (docs/USAGE.md § Log), distinct from LogLineRange's single-symbol -L
// form. since and until are forwarded to git's own --since/--until
// unparsed; git accepts anything from an ISO date to "2 weeks ago", and
// reimplementing that parsing here would only ever be a worse copy of
// git's own. paths is forwarded after "--" so pathspec magic still
// applies, exactly as every other pathspec-accepting method in this
// package; an empty paths reports the whole repository's history within
// the same date bounds, matching plain `git log --since=X`. Like Blame and
// LogLineRange, there is no "normal negative answer" of its own -- an
// unparseable date or an unwalkable path is a genuine failure -- so any
// non-zero exit is a *GitError.
func (r *Repo) Log(ctx context.Context, since, until string, paths []string, extra ...string) ([]byte, error) {
	args := logArgs(since, until, paths, extra)
	return r.checked(ctx, args...)
}

// LogTo is Log with git's output streamed to w as git produces it, so memory
// stays flat however long the history and a reader that stops early (`| head`)
// ends git's work early.
func (r *Repo) LogTo(ctx context.Context, w io.Writer, since, until string, paths []string, extra ...string) error {
	args := logArgs(since, until, paths, extra)
	res, err := r.runTo(ctx, nil, w, args...)
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return gitError(args, res)
	}
	return nil
}

func logArgs(since, until string, paths, extra []string) []string {
	args := []string{"log", "--no-textconv"}
	if since != "" {
		args = append(args, "--since="+since)
	}
	if until != "" {
		args = append(args, "--until="+until)
	}
	args = append(args, extra...)
	if len(paths) > 0 {
		args = append(args, "--")
		args = append(args, paths...)
	}
	return args
}

// CommitSummary is one commit's hash and subject, as RecentCommits and
// `rgit log --json` report it -- deliberately nothing more: those callers
// have no use for anything `git log --format` could add beyond the two
// fields the porcelain HASH<TAB>SUBJECT line already carries.
type CommitSummary struct {
	Hash    string `json:"hash"`
	Subject string `json:"subject"`
}

// RecentCommits returns the last limit commits reachable from HEAD, newest
// first, hash and subject only, via `git log -n limit --no-patch
// --format=%H%x09%s`. Bounding by count is git's own -n flag, not a slice
// on rgit's side after the fact -- git never produces more than limit
// commits to begin with.
//
// An unborn branch (no commit yet) reports no commits at all rather than a
// *GitError: RevParseVerify's own HEAD check is tried first, the same
// "unborn branch is a normal state" convention CommittableBase already
// applies, rather than pattern-matching `git log`'s
// own fatal-error text for the same fact. Pass headExists when the caller
// already knows HEAD names a commit (Status.OID is not "(initial)") so
// this method does not rev-parse again.
func (r *Repo) RecentCommits(ctx context.Context, limit int, headExists bool) ([]CommitSummary, error) {
	if !headExists {
		if _, ok, err := r.RevParseVerify(ctx, "HEAD"); err != nil {
			return nil, err
		} else if !ok {
			return nil, nil
		}
	}
	out, err := r.checked(ctx, "log", "-n", strconv.Itoa(limit), "--no-patch", "--format=%H%x09%s")
	if err != nil {
		return nil, err
	}
	return ParseCommitSummaries(out)
}

// ParseCommitSummaries splits git log's "%H%x09%s" format, one commit per
// line -- a plain tab-cut, the same shape parseNumstat already applies to a
// different git format string, and held to the same standard: strings.Cut's
// own found bool must be checked, not discarded, or a line with no tab at
// all (its whole text becomes "hash" with subject silently empty) is read
// as a bogus commit instead of the malformed line it is.
func ParseCommitSummaries(out []byte) ([]CommitSummary, error) {
	trimmed := strings.TrimRight(string(out), "\n")
	if trimmed == "" {
		return nil, nil
	}
	lines := strings.Split(trimmed, "\n")
	summaries := make([]CommitSummary, 0, len(lines))
	for _, line := range lines {
		hash, subject, ok := strings.Cut(line, "\t")
		if !ok {
			return nil, fmt.Errorf("gitx: malformed log summary line %q", line)
		}
		summaries = append(summaries, CommitSummary{Hash: hash, Subject: subject})
	}
	return summaries, nil
}

// MergeBase resolves the merge base of a and b via `git merge-base`, needed
// for a diff-scope's `A...B` symmetric range: the range's "old" content
// endpoint is the merge base, not A itself. ok is false when the two
// revisions share no common ancestor — a normal negative answer, not a
// failure.
func (r *Repo) MergeBase(ctx context.Context, a, b string) (sha string, ok bool, err error) {
	return r.optionalLine(ctx, "merge-base", a, b)
}

// RootAndPrefix answers both of openRepo's questions about where rgit was
// started -- the working tree's root, and the invocation directory's path
// relative to it, slash-terminated, or "" at the root itself -- in one git
// process. `git rev-parse` prints one line per requested rev, in the order
// asked, so --show-toplevel and --show-prefix together cost one exec per
// invocation instead of two.
//
// Both come from the same invocation: the prefix is the difference between
// the root and where rgit was started, so it cannot be recovered from the
// root afterwards, and it is what turns a caller's `a.go` into the
// root-relative `pkg/deep/a.go` rgit works in internally.
func (r *Repo) RootAndPrefix(ctx context.Context) (root, prefix string, err error) {
	out, err := r.checked(ctx, "rev-parse", "--show-toplevel", "--show-prefix")
	if err != nil {
		return "", "", err
	}
	// One line per rev. The prefix line is empty at the root, so exactly
	// one trailing newline comes off -- trimming every trailing newline
	// would collapse that empty field and leave a single line.
	lines := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	if len(lines) != 2 {
		return "", "", fmt.Errorf("gitx: rev-parse --show-toplevel --show-prefix: %q; want two lines", out)
	}
	return strings.TrimSuffix(lines[0], "\r"), strings.TrimSuffix(lines[1], "\r"), nil
}

// SplitNUL splits NUL-delimited `-z` output into its fields; empty output is
// nil, and leading or trailing NULs add no empty field.
func SplitNUL(out []byte) []string {
	start, end := 0, len(out)
	for start < end && out[start] == 0 {
		start++
	}
	for end > start && out[end-1] == 0 {
		end--
	}
	if start == end {
		return nil
	}
	trimmed := out[start:end]
	fields := make([]string, 0, bytes.Count(trimmed, []byte{0})+1)
	for len(trimmed) > 0 {
		field, rest, _ := cutNUL(trimmed)
		if len(field) > 0 {
			fields = append(fields, bytesString(field))
		}
		trimmed = rest
	}
	return fields
}

// HasConfig reports whether git config key is set at any level.
func (r *Repo) HasConfig(ctx context.Context, key string) bool {
	_, ok, err := r.optionalLine(ctx, "config", "--get", key)
	return ok && err == nil
}
