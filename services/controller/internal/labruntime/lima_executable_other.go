//go:build !unix

package labruntime

func resolveLimactl() (string, error) { return "", errLimaMissing }
