package simulation

// LogValues returns the key/value pairs of explain.Report.LogValues,
// preceded by the fixture key when the report has a name.
func (r Report) LogValues() []any {
	kv := r.Report.LogValues()
	if r.Fixture == "" {
		return kv
	}
	return append([]any{"fixture", r.Fixture}, kv...)
}
