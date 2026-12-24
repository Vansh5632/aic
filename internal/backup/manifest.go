package backup

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	backupv1 "github.com/vansh5632/aic/gen/go/backup/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

var jsonOut = protojson.MarshalOptions{UseProtoNames: true}

func writeJSON(path string, msg proto.Message) error {
	body, err := jsonOut.Marshal(msg)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, body, 0o600); err != nil {
		return err
	}
	f, err := os.Open(tmp)
	if err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	f.Close()
	return os.Rename(tmp, path)
}

func readManifest(dir string) (*backupv1.Manifest, error) {
	body, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return nil, err
	}
	var msg backupv1.Manifest
	if err := protojson.Unmarshal(body, &msg); err != nil {
		return nil, err
	}
	return &msg, nil
}

func writeFileList(path string, entries []proto.Message) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	for _, entry := range entries {
		body, err := jsonOut.Marshal(entry)
		if err != nil {
			return err
		}
		if _, err := f.Write(append(body, '\n')); err != nil {
			return err
		}
	}
	return f.Sync()
}

func fileSHA(path string) ([]byte, int64, error) {
	body, err := os.ReadFile(path)
	if err != nil {
		return nil, 0, err
	}
	sum := sha256.Sum256(body)
	return sum[:], int64(len(body)), nil
}

func encodeAccept(ids []string) string {
	if ids == nil {
		ids = []string{}
	}
	body, _ := json.Marshal(ids)
	return string(body)
}

func decodeAccept(raw string) map[string]bool {
	var ids []string
	_ = json.Unmarshal([]byte(raw), &ids)
	out := map[string]bool{}
	for _, id := range ids {
		out[id] = true
	}
	return out
}

func validName(name string) error {
	if name == "" || name == "." || name == ".." || filepath.Base(name) != name {
		return fmt.Errorf("export name must be one path element: %w", ErrRejected)
	}
	return nil
}
