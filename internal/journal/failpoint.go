package journal

import "os"

func hit(name string) error {
	if os.Getenv("AIC_FAILPOINT") == name {
		return ErrCrashed
	}
	return nil
}

// Hit stops at a named boundary when AIC_FAILPOINT equals name.
func Hit(name string) error {
	return hit(name)
}
