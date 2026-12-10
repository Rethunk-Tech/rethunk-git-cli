package resolve

// IsSpaceByte reports whether b is ASCII whitespace tracked as such in
// extents: space, tab, LF, CR.
func IsSpaceByte(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r'
}

// IsCloserByte reports whether b is a grouping closer: ) ] }.
func IsCloserByte(b byte) bool {
	return b == ')' || b == ']' || b == '}'
}
