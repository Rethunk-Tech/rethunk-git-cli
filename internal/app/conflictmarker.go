package app

import (
	"strings"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gitx"
)

const allowMarkersFlag = "--allow-conflict-markers"

// markerRefusal is why added conflict markers stop a commit or land, or "" when nothing does. A
// failed check refuses too.
func markerRefusal(found []string, err error) string {
	switch {
	case err != nil:
		return "cannot check for conflict markers: " + err.Error()
	case len(found) == 0:
		return ""
	}
	return "conflict markers added:\n  " + strings.Join(found, "\n  ") +
		"\nResolve those lines, or pass " + allowMarkersFlag + " if the text belongs there."
}

// landMarkers checks what revs add to what is about to be landed from repo.
func landMarkers(repo string, d landDeps, revs string) string {
	if d.allowMarkers {
		return ""
	}
	return markerRefusal(gitx.New(repo).AddedConflictMarkers(d.ctx, revs))
}
