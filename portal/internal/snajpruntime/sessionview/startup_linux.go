package sessionview

func readStartupAnchor(raw []byte) (StartupAnchor, bool) {
	var anchor StartupAnchor
	fields, err := decodeObject(raw)
	ok := err == nil && len(fields) == 4 && fields.read("seq", &anchor.Sequence) &&
		fields.read("end", &anchor.End) && fields.read("sha256", &anchor.SHA256) &&
		fields.read("context_sha256", &anchor.ContextSHA256) && anchor.Valid()
	return anchor, ok
}

func (a StartupAnchor) Matches(bound DirectWatermark) bool {
	return a.Valid() && (bound.Sequence == a.Sequence && bound.End == a.End && bound.SHA256 == a.SHA256 ||
		bound.Sequence > a.Sequence && bound.End > a.End)
}
