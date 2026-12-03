package headers

// Len is the number of paths that set a header.
func (r Rules) Len() int { return len(r.rules) }
