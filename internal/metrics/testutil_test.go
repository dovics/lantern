package metrics

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/dovics/lantern/internal/store"
)

func openTestStore(t *testing.T) (*store.Store, error) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "ipv6-test.db"))
	if err != nil {
		return nil, err
	}
	t.Cleanup(func() { _ = st.Close() })
	return st, nil
}

func readFileInTestdata(path string) ([]byte, error) {
	return os.ReadFile(filepath.Join("testdata", filepath.Base(path)))
}
