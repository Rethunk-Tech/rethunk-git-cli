package lsp

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const stdioTmpPrefix = "rgit-lsp-"

// newStdioTmp makes the private TMPDIR for one stdio server. The owner's pid
// is in the name so sweepStdioTmp can tell an abandoned dir (its rgit was
// SIGKILLed or OOM-killed, so no cleanup ran) from a live invocation's.
func newStdioTmp() (string, error) {
	return os.MkdirTemp("", stdioTmpPrefix+strconv.Itoa(os.Getpid())+"-")
}

const stdioTmpStale = 24 * time.Hour

// sweepStdioTmp removes scratch dirs left by rgit processes that died before
// killAndReap ran. Only dirs owned by this uid whose embedded pid is dead, or
// whose pid is alive but not an rgit process and whose mtime is older than a
// day, are touched. A recycled pid that is not rgit would otherwise pin the
// dir forever.
func sweepStdioTmp() {
	matches, _ := filepath.Glob(filepath.Join(os.TempDir(), stdioTmpPrefix+"*-*"))
	cutoff := time.Now().Add(-stdioTmpStale)
	for _, m := range matches {
		pidStr, _, _ := strings.Cut(strings.TrimPrefix(filepath.Base(m), stdioTmpPrefix), "-")
		pid, err := strconv.Atoi(pidStr)
		if err != nil || pid <= 0 {
			continue
		}
		info, err := os.Lstat(m)
		if err != nil || !info.IsDir() || !sameOwner(info) {
			continue
		}
		if pidDead(pid) || (info.ModTime().Before(cutoff) && notRgit(pid)) {
			_ = os.RemoveAll(m)
		}
	}
}

// notRgit is true only when argv proves pid is some other process. Unknown
// argv (no /proc, zombie, permission) is treated as maybe rgit so the dir
// is kept until pidDead.
func notRgit(pid int) bool {
	argv, ok := processArgv(pid)
	return ok && (len(argv) == 0 || filepath.Base(argv[0]) != "rgit")
}
