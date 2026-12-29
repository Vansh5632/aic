package broker

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"testing"
)

func TestFR12ParseAttemptLogAcceptsOneRegularFile(t *testing.T) {
	got, err := parseAttemptLog(bytes.NewReader(tarRegular(t, "abc.log", []byte("hello"))), "abc", 32)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "hello" {
		t.Fatalf("got %q", got)
	}
}

func TestFR12ParseAttemptLogAcceptsEmptyLog(t *testing.T) {
	got, err := parseAttemptLog(bytes.NewReader(tarRegular(t, "abc.log", nil)), "abc", 32)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("got %q", got)
	}
}

func TestFR12ParseAttemptLogRefusesSymlink(t *testing.T) {
	_, err := parseAttemptLog(bytes.NewReader(tarTyped(t, "abc.log", tar.TypeSymlink, "/etc/passwd", nil)), "abc", 32)
	if !errors.Is(err, ErrLogArchiveRefused) {
		t.Fatalf("got %v", err)
	}
}

func TestFR12ParseAttemptLogRefusesHardLink(t *testing.T) {
	_, err := parseAttemptLog(bytes.NewReader(tarTyped(t, "abc.log", tar.TypeLink, "other.log", nil)), "abc", 32)
	if !errors.Is(err, ErrLogArchiveRefused) {
		t.Fatalf("got %v", err)
	}
}

func TestFR12ParseAttemptLogRefusesDirectory(t *testing.T) {
	_, err := parseAttemptLog(bytes.NewReader(tarTyped(t, "abc.log", tar.TypeDir, "", nil)), "abc", 32)
	if !errors.Is(err, ErrLogArchiveRefused) {
		t.Fatalf("got %v", err)
	}
}

func TestFR12ParseAttemptLogRefusesDevice(t *testing.T) {
	_, err := parseAttemptLog(bytes.NewReader(tarTyped(t, "abc.log", tar.TypeChar, "", nil)), "abc", 32)
	if !errors.Is(err, ErrLogArchiveRefused) {
		t.Fatalf("got %v", err)
	}
}

func TestFR12ParseAttemptLogRefusesExtraEntry(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	writeTarFile(t, tw, "abc.log", []byte("one"))
	writeTarFile(t, tw, "other.log", []byte("two"))
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	_, err := parseAttemptLog(bytes.NewReader(buf.Bytes()), "abc", 32)
	if !errors.Is(err, ErrLogArchiveRefused) {
		t.Fatalf("got %v", err)
	}
}

func TestFR12ParseAttemptLogRefusesWrongName(t *testing.T) {
	_, err := parseAttemptLog(bytes.NewReader(tarRegular(t, "other.log", []byte("hello"))), "abc", 32)
	if !errors.Is(err, ErrLogArchiveRefused) {
		t.Fatalf("got %v", err)
	}
}

func TestFR12ParseAttemptLogRefusesHeaderSizeOverLimit(t *testing.T) {
	raw := tarHeaderOnly(t, "abc.log", tar.TypeReg, 33)
	_, err := parseAttemptLog(bytes.NewReader(raw), "abc", 32)
	if !errors.Is(err, ErrLogArchiveRefused) {
		t.Fatalf("got %v", err)
	}
}

func TestFR12ParseAttemptLogRefusesBodyShorterThanHeader(t *testing.T) {
	raw := tarHeaderOnly(t, "abc.log", tar.TypeReg, 8)
	raw = append(raw, []byte("short")...)
	_, err := parseAttemptLog(bytes.NewReader(raw), "abc", 32)
	if !errors.Is(err, ErrLogArchiveRefused) {
		t.Fatalf("got %v", err)
	}
}

func TestFR12ParseAttemptLogRefusesBodyLongerThanHeader(t *testing.T) {
	raw := tarRegular(t, "abc.log", []byte("abcd"))
	// Replace the recorded size with a smaller value after the body was written
	// for four bytes, then leave the extra body bytes in the stream.
	_ = raw
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	hdr := &tar.Header{Name: "abc.log", Mode: 0o600, Size: 4, Typeflag: tar.TypeReg}
	if err := tw.WriteHeader(hdr); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte("abcdEXTRA")); err != nil {
		// tar.Writer refuses a longer body. Build the mismatch by hand.
		_ = err
	}
	raw = tarHeaderOnly(t, "abc.log", tar.TypeReg, 4)
	raw = append(raw, []byte("abcdEXTRA")...)
	raw = append(raw, bytes.Repeat([]byte{0}, 512)...)
	_, err := parseAttemptLog(bytes.NewReader(raw), "abc", 32)
	if !errors.Is(err, ErrLogArchiveRefused) {
		t.Fatalf("got %v", err)
	}
}

func TestFR12ParseAttemptLogRefusesEmptyArchive(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	_, err := parseAttemptLog(bytes.NewReader(buf.Bytes()), "abc", 32)
	if !errors.Is(err, ErrLogArchiveRefused) {
		t.Fatalf("got %v", err)
	}
}

func TestFR12ParseAttemptLogStaysBoundedWhenHeaderClaimsHugeSize(t *testing.T) {
	raw := tarHeaderOnly(t, "abc.log", tar.TypeReg, 1<<40)
	r := &countingReader{r: bytes.NewReader(raw)}
	_, err := parseAttemptLog(r, "abc", 32)
	if !errors.Is(err, ErrLogArchiveRefused) {
		t.Fatalf("got %v", err)
	}
	if r.n > 32+8192+1+512 {
		t.Fatalf("read %d bytes from a huge header", r.n)
	}
}

func TestFR12ValidAttemptIDRejectsPath(t *testing.T) {
	if validAttemptID("../x") || validAttemptID("a/b") || validAttemptID("") {
		t.Fatal("path-like attempt id accepted")
	}
	if !validAttemptID("abc") {
		t.Fatal("plain attempt id refused")
	}
}

func TestFR12CopyAttemptLogRejectsBadAttemptID(t *testing.T) {
	c := &Client{}
	_, err := c.CopyAttemptLog(t.Context(), "cid", "../x", 32)
	if !errors.Is(err, ErrLogArchiveRefused) {
		t.Fatalf("got %v", err)
	}
}

func tarRegular(t *testing.T, name string, body []byte) []byte {
	t.Helper()
	return tarTyped(t, name, tar.TypeReg, "", body)
}

func tarTyped(t *testing.T, name string, typ byte, link string, body []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	hdr := &tar.Header{Name: name, Mode: 0o600, Typeflag: typ, Linkname: link}
	if typ == tar.TypeReg {
		hdr.Size = int64(len(body))
	}
	if err := tw.WriteHeader(hdr); err != nil {
		t.Fatal(err)
	}
	if typ == tar.TypeReg && len(body) > 0 {
		if _, err := tw.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func writeTarFile(t *testing.T, tw *tar.Writer, name string, body []byte) {
	t.Helper()
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(body); err != nil {
		t.Fatal(err)
	}
}

func tarHeaderOnly(t *testing.T, name string, typ byte, size int64) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: size, Typeflag: typ}); err != nil {
		t.Fatal(err)
	}
	// Do not close: closing would pad to the claimed size.
	return buf.Bytes()[:512]
}

type countingReader struct {
	r io.Reader
	n int
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}

func TestFR12ParseAttemptLogRefusesFIFO(t *testing.T) {
	_, err := parseAttemptLog(bytes.NewReader(tarTyped(t, "abc.log", tar.TypeFifo, "", nil)), "abc", 32)
	if !errors.Is(err, ErrLogArchiveRefused) {
		t.Fatalf("got %v", err)
	}
}
