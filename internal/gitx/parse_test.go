package gitx

import (
	"bytes"
	"slices"
	"strings"
	"testing"
	"unsafe"
)

func TestParseLsTreeLine(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		line    string
		want    LsTreeEntry
		wantErr bool
	}{
		{
			name: "blob",
			line: "100644 blob abcdef0123456789	path/to/file.go",
			want: LsTreeEntry{Mode: "100644", Type: "blob", SHA: "abcdef0123456789", Path: "path/to/file.go"},
		},
		{
			name: "path may contain a tab-free space",
			line: "100644 blob abcdef0123456789	path with spaces.go",
			want: LsTreeEntry{Mode: "100644", Type: "blob", SHA: "abcdef0123456789", Path: "path with spaces.go"},
		},
		{
			name:    "no tab",
			line:    "100644 blob abcdef0123456789 path/to/file.go",
			wantErr: true,
		},
		{
			name:    "wrong field count before tab",
			line:    "100644 blob	path/to/file.go",
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := parseLsTreeLine(tt.line)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("parseLsTreeLine(%q) = %+v, nil; want an error", tt.line, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseLsTreeLine(%q) = %v", tt.line, err)
			}
			if got != tt.want {
				t.Errorf("parseLsTreeLine(%q) = %+v; want %+v", tt.line, got, tt.want)
			}
		})
	}
}

func TestParseRawNumstat(t *testing.T) {
	t.Parallel()
	zero, a, b := strings.Repeat("0", 40), strings.Repeat("a", 40), strings.Repeat("b", 40)
	in := ":100644 100755 " + a + " " + b + " M\x00run.sh\x00" +
		":100644 100644 " + a + " " + a + " R100\x00old name.go\x00:new.go\x00" +
		":000000 100644 " + zero + " " + b + " A\x00added.go\x00" +
		":160000 160000 " + a + " " + a + " M\x00sub\x00" +
		":000000 000000 " + zero + " " + zero + " U\x00both.go\x00" +
		":100644 100644 " + a + " " + zero + " M\x00both.go\x00" +
		"0\t0\trun.sh\x00" + "0\t0\t\x00old name.go\x00:new.go\x00" + "3\t0\tadded.go\x00" + "0\t0\tsub\x00" + "2\t1\tboth.go\x00"
	got, err := parseRawNumstat([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	want := []NumstatEntry{
		{Added: "0", Deleted: "0", Path: "run.sh", OldMode: "100644", NewMode: "100755", Status: 'M'},
		{Added: "0", Deleted: "0", Path: ":new.go", OldPath: "old name.go", OldMode: "100644", NewMode: "100644", Status: 'R', SameObject: true},
		{Added: "3", Deleted: "0", Path: "added.go", OldMode: "000000", NewMode: "100644", Status: 'A'},
		{Added: "0", Deleted: "0", Path: "sub", OldMode: "160000", NewMode: "160000", Status: 'M', SameObject: true},
		// Unmerged: no single record describes it, so the modes stay unknown.
		{Added: "2", Deleted: "1", Path: "both.go"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("parseRawNumstat =\n%+v\nwant\n%+v", got, want)
	}
	if _, err := parseRawNumstat([]byte(":100644 100644 M\x00a.go\x00")); err == nil {
		t.Error("a raw record with too few fields parsed; want an error")
	}
}

func TestParseNumstat(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		in      string
		want    []NumstatEntry
		wantErr bool
	}{
		{name: "empty", in: "", want: nil},
		{
			name: "one file",
			in:   "1\t2\ta.go\x00",
			want: []NumstatEntry{{Added: "1", Deleted: "2", Path: "a.go"}},
		},
		{
			name: "binary counts stay dashes",
			in:   "-\t-\tlogo.png\x00",
			want: []NumstatEntry{{Added: "-", Deleted: "-", Path: "logo.png"}},
		},
		{
			// A rename names both sides in their own fields, so a name
			// holding a tab or a quote needs no shorthand parsing.
			name: "rename names both sides",
			in:   "0\t0\t\x00old name.go\x00new\tname.go\x00",
			want: []NumstatEntry{{Added: "0", Deleted: "0", OldPath: "old name.go", Path: "new\tname.go"}},
		},
		{
			// The name is never escaped: a quote, tab or newline is its
			// own bytes here, unlike the newline form git C-quotes.
			name: "a special name stays literal",
			in:   "1\t1\tq\"uote\tname.go\x00",
			want: []NumstatEntry{{Added: "1", Deleted: "1", Path: "q\"uote\tname.go"}},
		},
		{
			name:    "missing counts column is malformed",
			in:      "1\ta.go\x00",
			wantErr: true,
		},
		{
			name:    "rename without both names is malformed",
			in:      "0\t0\t\x00old name.go\x00",
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := parseNumstat([]byte(tt.in))
			if tt.wantErr {
				if err == nil {
					t.Fatalf("parseNumstat(%q) = %+v, nil; want an error", tt.in, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseNumstat(%q) = %v", tt.in, err)
			}
			if len(got) != len(tt.want) {
				t.Fatalf("parseNumstat(%q) len = %d; want %d (%+v)", tt.in, len(got), len(tt.want), got)
			}
			for i := range tt.want {
				if got[i] != tt.want[i] {
					t.Errorf("parseNumstat(%q)[%d] = %+v; want %+v", tt.in, i, got[i], tt.want[i])
				}
			}
		})
	}
}

func TestNULParsersReturnViewsIntoInput(t *testing.T) {
	t.Parallel()

	names := []byte("\x00first\x00second\x00")
	gotNames := SplitNUL(names)
	if len(gotNames) != 2 || parserStringData(gotNames[0]) != &names[1] {
		t.Fatalf("SplitNUL(%q) = %q; want fields backed by the input", names, gotNames)
	}

	numstat := []byte("1\t2\tfile.go\x00")
	gotEntries, err := parseNumstat(numstat)
	if err != nil {
		t.Fatalf("parseNumstat: %v", err)
	}
	path := bytes.Index(numstat, []byte("file.go"))
	if len(gotEntries) != 1 || parserStringData(gotEntries[0].Path) != &numstat[path] {
		t.Fatalf("parseNumstat(%q) = %+v; want path backed by the input", numstat, gotEntries)
	}
}

func parserStringData(s string) *byte {
	// #nosec G103 -- this observes the parser's zero-copy backing address without mutation.
	return unsafe.StringData(s)
}

func TestParseCommitSummaries(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		in      string
		want    []CommitSummary
		wantErr bool
	}{
		{name: "empty", in: "", want: nil},
		{
			name: "hash and subject",
			in:   "abcdef0123456789\tfeat(cli): add flag\n",
			want: []CommitSummary{{Hash: "abcdef0123456789", Subject: "feat(cli): add flag"}},
		},
		{
			name: "subject may contain further tabs",
			in:   "abcdef0123456789\tsubject\twith\ttabs\n",
			want: []CommitSummary{{Hash: "abcdef0123456789", Subject: "subject\twith\ttabs"}},
		},
		{
			name:    "no tab is malformed, not a hash with empty subject",
			in:      "abcdef0123456789 only\n",
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := ParseCommitSummaries([]byte(tt.in))
			if tt.wantErr {
				if err == nil {
					t.Fatalf("ParseCommitSummaries(%q) = %+v, nil; want an error", tt.in, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseCommitSummaries(%q) = %v", tt.in, err)
			}
			if len(got) != len(tt.want) {
				t.Fatalf("ParseCommitSummaries(%q) len = %d; want %d (%+v)", tt.in, len(got), len(tt.want), got)
			}
			for i := range tt.want {
				if got[i] != tt.want[i] {
					t.Errorf("ParseCommitSummaries(%q)[%d] = %+v; want %+v", tt.in, i, got[i], tt.want[i])
				}
			}
		})
	}
}

func TestReadCatFileBatchResponses(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		in      string
		count   int
		maxBlob int
		want    []BatchCatFileResult
		wantErr bool
	}{
		{
			name:  "blob then missing",
			in:    "abc blob 4\nhey\n\nHEAD:gone.go missing\n",
			count: 2,
			want: []BatchCatFileResult{
				{Content: []byte("hey\n"), Exists: true},
				{Exists: false},
			},
		},
		{
			name:  "missing object name may contain spaces",
			in:    "HEAD:path with spaces.go missing\n",
			count: 1,
			want:  []BatchCatFileResult{{Exists: false}},
		},
		{
			name:  "submodule has no content bytes",
			in:    "0123456789abcdef submodule\n",
			count: 1,
			want:  []BatchCatFileResult{{Exists: false}},
		},
		{
			name:    "malformed header",
			in:      "not-a-header\n",
			count:   1,
			wantErr: true,
		},
		{
			name:    "negative size",
			in:      "abc blob -1\n",
			count:   1,
			wantErr: true,
		},
		{
			name:    "short read",
			in:      "",
			count:   1,
			wantErr: true,
		},
		{
			// Past the cap the content is drained and dropped, so a huge blob
			// costs no memory while the responses after it still parse.
			name:    "blob over the cap is drained, not buffered",
			in:      "abc blob 8\n12345678\nHEAD:gone.go missing\n",
			count:   2,
			maxBlob: 4,
			want: []BatchCatFileResult{
				{Exists: true, TooLarge: true},
				{Exists: false},
			},
		},
		{
			name:    "the cap is inclusive",
			in:      "abc blob 4\nhey\n\n",
			count:   1,
			maxBlob: 4,
			want:    []BatchCatFileResult{{Content: []byte("hey\n"), Exists: true}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			maxBlob := tt.maxBlob
			if maxBlob == 0 {
				maxBlob = BatchCatFileMaxBlob
			}
			got, err := readCatFileBatchResponses(strings.NewReader(tt.in), tt.count, maxBlob, false)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("readCatFileBatchResponses(%q) = %+v, nil; want an error", tt.in, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("readCatFileBatchResponses(%q) = %v", tt.in, err)
			}
			if len(got) != len(tt.want) {
				t.Fatalf("len = %d; want %d", len(got), len(tt.want))
			}
			for i := range tt.want {
				if got[i].Exists != tt.want[i].Exists || got[i].TooLarge != tt.want[i].TooLarge || string(got[i].Content) != string(tt.want[i].Content) {
					t.Errorf("[%d] = {Exists:%v TooLarge:%v Content:%q}; want {Exists:%v TooLarge:%v Content:%q}",
						i, got[i].Exists, got[i].TooLarge, got[i].Content, tt.want[i].Exists, tt.want[i].TooLarge, tt.want[i].Content)
				}
			}
		})
	}
}
