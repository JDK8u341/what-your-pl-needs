package suites

import (
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// fixtureTreeRoot computes the #42 SPEC's public Merkle serialization from an
// actual directory without using the reference, a candidate manifest, or any
// candidate-reported checksum. os.ReadDir sorts immediate child basenames.
func fixtureTreeRoot(dir string) (string, error) {
	_, digest, err := hashFixtureNode(dir)
	return fmt.Sprintf("%x", digest), err
}
func hashFixtureNode(path string) (byte, []byte, error) {
	st, err := os.Lstat(path)
	if err != nil {
		return 0, nil, err
	}
	h := sha256.New()
	switch {
	case st.IsDir():
		h.Write([]byte("tree\x00"))
		children, err := os.ReadDir(path)
		if err != nil {
			return 0, nil, err
		}
		for _, e := range children {
			kind, d, err := hashFixtureNode(filepath.Join(path, e.Name()))
			if err != nil {
				return 0, nil, err
			}
			fmt.Fprintf(h, "%c:%s\x00", kind, e.Name())
			h.Write(d)
		}
		return 'D', h.Sum(nil), nil
	case st.Mode()&os.ModeSymlink != 0:
		dest, err := os.Readlink(path)
		if err != nil {
			return 0, nil, err
		}
		fmt.Fprintf(h, "link\x00%s", dest)
		return 'L', h.Sum(nil), nil
	case st.Mode().IsRegular():
		f, err := os.Open(path)
		if err != nil {
			return 0, nil, err
		}
		payload := sha256.New()
		n, err := io.Copy(payload, f)
		closeErr := f.Close()
		if err != nil {
			return 0, nil, err
		}
		if closeErr != nil {
			return 0, nil, closeErr
		}
		fmt.Fprintf(h, "blob\x00%d\x00", n)
		h.Write(payload.Sum(nil))
		return 'F', h.Sum(nil), nil
	default:
		return 0, nil, fmt.Errorf("unexpected fixture node: %s", path)
	}
}
