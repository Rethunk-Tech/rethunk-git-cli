package synth

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

var (
	goImportSpec    = regexp.MustCompile(`(?m)^[ \t]*(?:import[ \t]+)?(?:\([ \t]*)?(?:([\w.]+)[ \t]+)?"([^"]+)"`)
	tsImportClause  = regexp.MustCompile(`(?s)\bimport\s+([^'";]*?)\s+from\s*['"]`)
	pyImportNames   = regexp.MustCompile(`(?m)^[ \t]*import[ \t]+([^\n#]+)`)
	pyFromImport    = regexp.MustCompile(`(?m)^[ \t]*from[ \t]+\S+[ \t]+import[ \t]+(?:\(([^)]*)\)|([^\n#(]+))`)
	pyComment       = regexp.MustCompile(`#[^\n]*`)
	goMajorVersion  = regexp.MustCompile(`^v\d+$`)
	importLanguages = []string{"go", "typescript", "tsx", "python"}
)

// importBindings lists the identifiers an @imports run brings into scope. It
// reads the text, not the tree: a Go package name is guessed from its import
// path, and a miss only costs a notice.
func importBindings(lang string, imports []byte) []string {
	var out []string
	switch lang {
	case "go":
		for _, m := range goImportSpec.FindAllSubmatch(imports, -1) {
			if name := goImportName(string(m[1]), string(m[2])); isIdentifier(name) && name != "_" {
				out = append(out, name)
			}
		}
	case "typescript", "tsx":
		for _, m := range tsImportClause.FindAllSubmatch(imports, -1) {
			out = append(out, clauseBindings(strings.NewReplacer("{", " ", "}", " ").Replace(string(m[1])), false)...)
		}
	case "python":
		for _, m := range pyImportNames.FindAllSubmatch(imports, -1) {
			out = append(out, clauseBindings(string(m[1]), true)...)
		}
		for _, m := range pyFromImport.FindAllSubmatch(imports, -1) {
			out = append(out, clauseBindings(string(pyComment.ReplaceAll(m[1], nil))+string(m[2]), false)...)
		}
	}
	return out
}

// clauseBindings lists what a comma-separated import clause binds: "X",
// "X as Y" and "type X" all bind their last word. dotted is Python's
// `import a.b`, which binds a.
func clauseBindings(list string, dotted bool) []string {
	var out []string
	for item := range strings.SplitSeq(list, ",") {
		fields := strings.Fields(item)
		if len(fields) == 0 {
			continue
		}
		name := fields[len(fields)-1]
		if dotted && len(fields) == 1 {
			name, _, _ = strings.Cut(name, ".")
		}
		if isIdentifier(name) {
			out = append(out, name)
		}
	}
	return out
}

// goImportName guesses the package name a Go import path binds; an alias wins.
func goImportName(alias, importPath string) string {
	if alias != "" {
		return alias
	}
	path := strings.Split(importPath, "/")
	name := path[len(path)-1]
	if goMajorVersion.MatchString(name) && len(path) > 1 {
		name = path[len(path)-2]
	}
	name, _, _ = strings.Cut(strings.TrimPrefix(name, "go-"), ".")
	return name
}

// opTarget is op's worktree declaration as a FILE:SYMBOL target, or the bare
// path when no declaration has exactly that extent.
func (fp *filePlan) opTarget(op editOp) string {
	for _, name := range fp.workOrder {
		if res, err := fp.workFile.Resolve(name); err == nil && res.Extent.Start == op.wstart && res.Extent.End == op.wend {
			return fp.path + ":" + name
		}
	}
	return fp.path
}

// importNotices names each staged symbol that uses an import binding the
// worktree's @imports has and HEAD's lacks: committed without @imports, the
// symbol lands referring to a name its file does not import.
func (fp *filePlan) importNotices(named map[string]bool) []string {
	if !fp.headExists || !fp.workExists || named["@imports"] || !slices.Contains(importLanguages, fp.lang.Name()) {
		return nil
	}
	workRes, err := fp.workFile.Resolve("@imports")
	if err != nil {
		return nil
	}
	var headImports []byte
	if headRes, err := fp.headFile.Resolve("@imports"); err == nil {
		headImports = fp.headSrc[headRes.Extent.Start:headRes.Extent.End]
	}
	had := importBindings(fp.lang.Name(), headImports)
	var added []string
	for _, b := range importBindings(fp.lang.Name(), fp.workSrc[workRes.Extent.Start:workRes.Extent.End]) {
		if !slices.Contains(had, b) && !slices.Contains(added, b) {
			added = append(added, b)
		}
	}
	if len(added) == 0 {
		return nil
	}

	var notices []string
	for _, op := range fp.ops {
		if op.wend <= op.wstart || op.wstart >= workRes.Extent.Start && op.wend <= workRes.Extent.End {
			continue
		}
		text := fp.workSrc[op.wstart:op.wend]
		var used []string
		for _, b := range added {
			if referencesIdentifier(text, b) {
				used = append(used, b)
			}
		}
		if len(used) == 0 {
			continue
		}
		notices = append(notices, fmt.Sprintf("%s uses %s, imported only in the worktree; add %s:@imports", fp.opTarget(op), strings.Join(used, ", "), fp.path))
	}
	return notices
}
