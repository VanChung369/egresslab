package control

// ReadStateFile and ReplaceStateFile keep another package's state file as control keeps its own: on
// Windows a reader never blocks a replace, and a filter's brief refusal is retried.
func ReadStateFile(path string) ([]byte, error) { return readStateFile(path) }

func ReplaceStateFile(tmp, path string) error { return replaceStateFile(tmp, path) }
