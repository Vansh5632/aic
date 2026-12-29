package broker

import (
	"archive/tar"
	"context"
	"errors"
	"io"
	"path"
	"strings"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/client"
)

// ErrLogArchiveRefused is returned when the container archive is not exactly
// one regular file with the expected attempt log name.
var ErrLogArchiveRefused = errors.New("log archive refused")

const (
	attemptLogDir       = "/run/aic-launcher"
	tarFramingAllowance = 8192
)

func validAttemptID(value string) bool {
	if len(value) < 1 || len(value) > 128 {
		return false
	}
	for i := 0; i < len(value); i++ {
		b := value[i]
		if (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '.' || b == '_' || b == '-' {
			continue
		}
		return false
	}
	return true
}

// parseAttemptLog reads one tar stream and returns the attempt log bytes.
// The stream is untrusted. The reader never extracts to disk and never
// allocates from a header size above logMaxBytes.
func parseAttemptLog(r io.Reader, attemptID string, logMaxBytes int64) ([]byte, error) {
	if !validAttemptID(attemptID) || logMaxBytes <= 0 {
		return nil, ErrLogArchiveRefused
	}
	limited := &overflowReader{r: r, remain: logMaxBytes + tarFramingAllowance + 1}
	tr := tar.NewReader(limited)
	hdr, err := tr.Next()
	if err != nil {
		return nil, ErrLogArchiveRefused
	}
	if path.Base(hdr.Name) != attemptID+".log" || strings.Contains(hdr.Name, "..") {
		return nil, ErrLogArchiveRefused
	}
	if hdr.Typeflag != tar.TypeReg || hdr.Linkname != "" {
		return nil, ErrLogArchiveRefused
	}
	if hdr.Size < 0 || hdr.Size > logMaxBytes {
		return nil, ErrLogArchiveRefused
	}
	data := make([]byte, hdr.Size)
	if _, err := io.ReadFull(tr, data); err != nil {
		return nil, ErrLogArchiveRefused
	}
	if _, err := tr.Next(); err == nil {
		return nil, ErrLogArchiveRefused
	} else if !errors.Is(err, io.EOF) {
		return nil, ErrLogArchiveRefused
	}
	if limited.overflow {
		return nil, ErrLogArchiveRefused
	}
	return data, nil
}

// CopyAttemptLog copies /run/aic-launcher/<attempt_id>.log out of one container.
// It works for a stopped container. The archive is checked in memory.
func (c *Client) CopyAttemptLog(ctx context.Context, containerID, attemptID string, logMaxBytes int64) ([]byte, error) {
	if !validAttemptID(attemptID) || logMaxBytes <= 0 {
		return nil, ErrLogArchiveRefused
	}
	if c == nil || c.cli == nil {
		return nil, ErrLogArchiveRefused
	}
	res, err := c.cli.CopyFromContainer(ctx, containerID, client.CopyFromContainerOptions{
		SourcePath: attemptLogDir + "/" + attemptID + ".log",
	})
	if err != nil {
		if cerrdefs.IsNotFound(err) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	defer res.Content.Close()
	if !res.Stat.Mode.IsRegular() || res.Stat.LinkTarget != "" {
		return nil, ErrLogArchiveRefused
	}
	if res.Stat.Size < 0 || res.Stat.Size > logMaxBytes {
		return nil, ErrLogArchiveRefused
	}
	return parseAttemptLog(res.Content, attemptID, logMaxBytes)
}

type overflowReader struct {
	r        io.Reader
	remain   int64
	overflow bool
}

func (o *overflowReader) Read(p []byte) (int, error) {
	if o.remain <= 0 {
		o.overflow = true
		return 0, ErrLogArchiveRefused
	}
	if int64(len(p)) > o.remain {
		p = p[:o.remain]
	}
	n, err := o.r.Read(p)
	o.remain -= int64(n)
	if o.remain <= 0 {
		o.overflow = true
	}
	return n, err
}
