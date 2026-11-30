//go:build !windows

package agents

// opensWith: only Windows says which app opens a type of file.
func opensWith(string) Opener { return Opener{} }
