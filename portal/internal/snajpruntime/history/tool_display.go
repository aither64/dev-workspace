package history

// toolDisplay contains presentation only. Canonical row identity, proof and
// delivery checks use the original marker fields.
type toolDisplay struct {
	name, status, details string
	startSequence         uint64
}
