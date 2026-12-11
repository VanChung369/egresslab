package transport

// Launch is what an adapter asks to run: its arguments, plus its fixed environment allowlist and the values.
type Launch struct {
	Args    []string
	Allowed []string
	Values  map[string]string
}
