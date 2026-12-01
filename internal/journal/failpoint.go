package journal

import "os"

func hit(name string) error {
	if os.Getenv("AIC_FAILPOINT") == name {
		return ErrCrashed
	}
	return nil
}
