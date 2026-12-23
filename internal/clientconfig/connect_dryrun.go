package clientconfig

import (
	"net/http"
	"os"
	"sync/atomic"
	"time"
)

type countingTransport struct {
	inner http.RoundTripper
	n     atomic.Int64
}

func (t *countingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	t.n.Add(1)
	return t.inner.RoundTrip(r)
}

func (t *countingTransport) Requests() int64 { return t.n.Load() }

type countingRoot struct {
	inner rootFS
	// n is shared by every wrapper of one operation. One write opens more
	// than one root — BackupAndWrite opens a root for the backup and
	// WriteFileAtomic opens another for the target — so a counter that
	// belonged to the wrapper would either split the tally in two or, worse,
	// make the wrapper reuse itself and drop the first root on the floor: the
	// wrapper's inner would point at the second root and the first root's
	// descriptor would never be closed.
	n *atomic.Int64
}

func newCountingRoot(inner rootFS) *countingRoot {
	return &countingRoot{inner: inner, n: &atomic.Int64{}}
}

func newCounter() *countingRoot {
	return newCountingRoot(nil)
}

func (r *countingRoot) Writes() int64 { return r.n.Load() }

func (r *countingRoot) count() { r.n.Add(1) }

func (r *countingRoot) OpenFile(name string, flag int, perm os.FileMode) (*os.File, error) {
	if flag&(os.O_WRONLY|os.O_RDWR|os.O_CREATE|os.O_APPEND|os.O_TRUNC) != 0 {
		r.count()
	}
	return r.inner.OpenFile(name, flag, perm)
}

func (r *countingRoot) Create(name string) (*os.File, error) {
	r.count()
	return r.inner.Create(name)
}

func (r *countingRoot) Mkdir(name string, perm os.FileMode) error {
	r.count()
	return r.inner.Mkdir(name, perm)
}

func (r *countingRoot) MkdirAll(path string, perm os.FileMode) error {
	r.count()
	return r.inner.MkdirAll(path, perm)
}

func (r *countingRoot) Remove(name string) error {
	r.count()
	return r.inner.Remove(name)
}

func (r *countingRoot) RemoveAll(path string) error {
	r.count()
	return r.inner.RemoveAll(path)
}

func (r *countingRoot) WriteFile(name string, data []byte, perm os.FileMode) error {
	r.count()
	return r.inner.WriteFile(name, data, perm)
}

func (r *countingRoot) Rename(oldName, newName string) error {
	r.count()
	return r.inner.Rename(oldName, newName)
}

func (r *countingRoot) Chmod(name string, mode os.FileMode) error {
	r.count()
	return r.inner.Chmod(name, mode)
}

func (r *countingRoot) Chown(name string, uid, gid int) error {
	r.count()
	return r.inner.Chown(name, uid, gid)
}

func (r *countingRoot) Chtimes(name string, atime time.Time, mtime time.Time) error {
	r.count()
	return r.inner.Chtimes(name, atime, mtime)
}

func (r *countingRoot) Symlink(oldName, newName string) error {
	r.count()
	return r.inner.Symlink(oldName, newName)
}

func (r *countingRoot) Link(oldName, newName string) error {
	r.count()
	return r.inner.Link(oldName, newName)
}

func (r *countingRoot) Open(name string) (*os.File, error) { return r.inner.Open(name) }

func (r *countingRoot) Stat(name string) (os.FileInfo, error) { return r.inner.Stat(name) }

func (r *countingRoot) Close() error { return r.inner.Close() }

func countingRootHook(counter *countingRoot) hooks {
	return hooks{
		openRoot: func(baseResolved string) (rootFS, error) {
			inner, err := defaultHooks.openRoot(baseResolved)
			if err != nil {
				return nil, err
			}
			return &countingRoot{inner: inner, n: counter.n}, nil
		},
	}
}
