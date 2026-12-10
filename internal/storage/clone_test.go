package storage

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"
)

func TestFR43AllowedCloneURLRejectsNonGlobalLiterals(t *testing.T) {
	urls := []string{
		"https://127.0.0.1/a.git",
		"https://10.0.0.1/a.git",
		"https://169.254.169.254/a.git",
		"https://[::1]/a.git",
		"https://[fc00::1]/a.git",
		"https://[fe80::1]/a.git",
		"https://[ff02::1]/a.git",
		"https://[ff00::1]/a.git",
		"https://0.0.0.0/a.git",
		"https://[::]/a.git",
		"https://224.0.0.1/a.git",
		"https://[::ffff:127.0.0.1]/a.git",
		"https://[::ffff:10.0.0.1]/a.git",
		"https://[::ffff:169.254.169.254]/a.git",
		"git://127.0.0.1/a.git",
		"git://169.254.169.254/a.git",
	}
	for _, raw := range urls {
		err := AllowedCloneURL(raw)
		if !errors.Is(err, ErrDefinitive) {
			t.Errorf("%s: got %v, want ErrDefinitive", raw, err)
		}
	}
}

func TestFR43AllowedCloneURLAcceptsGlobalUnicastLiteral(t *testing.T) {
	for _, raw := range []string{
		"https://1.1.1.1/a.git",
		"git://1.1.1.1/a.git",
		"https://[::ffff:1.1.1.1]/a.git",
		"https://[2606:4700:4700::1111]/a.git",
	} {
		if err := AllowedCloneURL(raw); err != nil {
			t.Errorf("%s: %v", raw, err)
		}
	}
}

func TestFR43AllowedCloneURLRejectsUserinfo(t *testing.T) {
	err := AllowedCloneURL("https://user:pass@1.1.1.1/a.git")
	if !errors.Is(err, ErrDefinitive) {
		t.Fatalf("got %v, want ErrDefinitive", err)
	}
}

func TestFR43AllowedCloneURLRejectsOtherSchemes(t *testing.T) {
	err := AllowedCloneURL("ssh://1.1.1.1/a.git")
	if !errors.Is(err, ErrDefinitive) {
		t.Fatalf("got %v, want ErrDefinitive", err)
	}
}

func TestFR43LiteralDoesNotUseLookup(t *testing.T) {
	err := allowedCloneURL("https://127.0.0.1/a.git", func(string) ([]net.IP, error) {
		t.Fatal("lookup called for an IP literal")
		return nil, nil
	})
	if !errors.Is(err, ErrDefinitive) {
		t.Fatalf("got %v, want ErrDefinitive", err)
	}
	err = allowedCloneURL("https://1.1.1.1/a.git", func(string) ([]net.IP, error) {
		t.Fatal("lookup called for an IP literal")
		return nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestFR43AllowedCloneURLRejectsLookupFailure(t *testing.T) {
	lookup := func(string) ([]net.IP, error) {
		return nil, errors.New("no such host")
	}
	err := allowedCloneURL("https://example.invalid/a.git", lookup)
	if !errors.Is(err, ErrDefinitive) {
		t.Fatalf("got %v, want ErrDefinitive", err)
	}
}

func TestFR43AllowedCloneURLRejectsEmptyLookup(t *testing.T) {
	lookup := func(string) ([]net.IP, error) {
		return nil, nil
	}
	err := allowedCloneURL("https://example.invalid/a.git", lookup)
	if !errors.Is(err, ErrDefinitive) {
		t.Fatalf("got %v, want ErrDefinitive", err)
	}
}

func TestFR43NilLookupStillClassifiesLiterals(t *testing.T) {
	if err := allowedCloneURL("https://1.1.1.1/a.git", nil); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{
		"https://127.0.0.1/a.git",
		"https://10.0.0.1/a.git",
		"https://169.254.169.254/a.git",
	} {
		err := allowedCloneURL(raw, nil)
		if !errors.Is(err, ErrDefinitive) {
			t.Errorf("%s: got %v, want ErrDefinitive", raw, err)
		}
	}
}

func TestFR43ResolvedAddressMustBeGlobalUnicast(t *testing.T) {
	public := net.ParseIP("1.1.1.1")
	private := net.ParseIP("10.1.2.3")
	mappedPrivate := net.ParseIP("::ffff:192.168.1.1")
	mappedMeta := net.ParseIP("::ffff:169.254.169.254")

	err := allowedCloneURL("https://example.com/a.git", func(string) ([]net.IP, error) {
		return []net.IP{public}, nil
	})
	if err != nil {
		t.Fatalf("public lookup: %v", err)
	}
	for _, addrs := range [][]net.IP{
		{private},
		{public, private},
		{mappedPrivate},
		{mappedMeta},
		{nil},
	} {
		err := allowedCloneURL("https://example.com/a.git", func(string) ([]net.IP, error) {
			return addrs, nil
		})
		if !errors.Is(err, ErrDefinitive) {
			t.Fatalf("%v: got %v, want ErrDefinitive", addrs, err)
		}
	}
}

func TestFR43CloneDoesNotRunGitForRejectedHost(t *testing.T) {
	err := (CloneConfig{
		Timeout: time.Second,
		Run: func(context.Context, string, string) error {
			t.Fatal("git ran for a rejected clone URL")
			return nil
		},
	}).Clone(context.Background(), "https://127.0.0.1/a.git", t.TempDir())
	if !errors.Is(err, ErrDefinitive) {
		t.Fatalf("got %v, want ErrDefinitive", err)
	}
}
