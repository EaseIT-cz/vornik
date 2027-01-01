package sqlitetest

import (
	"sync"
	"testing"
	"time"
	"unsafe"

	"modernc.org/libc"
	sqlite3 "modernc.org/sqlite/lib"
)

// A disk that stalls on fsync is what made parallel writers fail with
// "database is locked" (GitHub #1349: one fsync of the write-ahead log took
// 10.8 s). A test cannot order one from the operating system, so SlowWALSync
// puts a pause into SQLite's own file layer: a copy of the default VFS whose
// files wait before they sync. Files open as before and the real sync still
// runs.
var slowDisk struct {
	once    sync.Once
	mu      sync.Mutex
	prefix  string                   // the database path whose log is slow; "" for none
	pause   time.Duration            // before each sync
	names   map[uintptr]string       // open file -> path
	methods map[uintptr]*slowMethods // the default VFS's method table -> ours
	open    func(*libc.TLS, uintptr, uintptr, uintptr, int32, uintptr) int32
	failed  string
}

// slowMethods is one method table of the default VFS with xSync replaced. The
// tables live in SQLite's memory, where the garbage collector does not see the
// function they name, so slow is kept here.
type slowMethods struct {
	table uintptr
	slow  func(*libc.TLS, uintptr, int32) int32
}

// SlowWALSync makes every fsync of path's write-ahead log take at least pause
// until the test ends. Connections opened before the first call in a test
// binary are not affected: call it before the database is opened, with a pause
// of 0 if the setup should be fast, and again to start the stall.
func SlowWALSync(t testing.TB, path string, pause time.Duration) {
	t.Helper()
	slowDisk.once.Do(installSlowDisk)
	slowDisk.mu.Lock()
	failed := slowDisk.failed
	slowDisk.mu.Unlock()
	if failed != "" {
		t.Fatal(failed)
	}
	set := func(prefix string, d time.Duration) {
		slowDisk.mu.Lock()
		defer slowDisk.mu.Unlock()
		slowDisk.prefix, slowDisk.pause = prefix, d
	}
	set(path, pause)
	t.Cleanup(func() { set("", 0) })
}

func installSlowDisk() {
	d := &slowDisk
	d.names, d.methods = map[uintptr]string{}, map[uintptr]*slowMethods{}
	tls := libc.NewTLS()
	defer tls.Close()
	def := sqlite3.Xsqlite3_vfs_find(tls, 0)
	if def == 0 {
		d.failed = "slow disk: SQLite has no default VFS"
		return
	}
	var vfs sqlite3.Tsqlite3_vfs
	own := copyOf(tls, def, unsafe.Sizeof(vfs))
	name, err := libc.CString("slowdisk")
	if own == 0 || err != nil {
		d.failed = "slow disk: no memory"
		return
	}
	d.open = *(*func(*libc.TLS, uintptr, uintptr, uintptr, int32, uintptr) int32)(cFunc(word(def + unsafe.Offsetof(vfs.FxOpen))))
	libc.AssignPtrUintptr(own+unsafe.Offsetof(vfs.FzName), name)
	libc.AssignPtrUintptr(own+unsafe.Offsetof(vfs.FpNext), 0)
	libc.AssignPtrUintptr(own+unsafe.Offsetof(vfs.FxOpen), funcPointer(openOnSlowDisk))
	if rc := sqlite3.Xsqlite3_vfs_register(tls, own, 1); rc != sqlite3.SQLITE_OK {
		d.failed = "slow disk: register the VFS"
	}
}

func openOnSlowDisk(tls *libc.TLS, vfs, name, file uintptr, flags int32, outFlags uintptr) int32 {
	d := &slowDisk
	rc := d.open(tls, vfs, name, file, flags, outFlags)
	methods := word(file) // the first field of sqlite3_file
	if rc != sqlite3.SQLITE_OK || methods == 0 || name == 0 {
		return rc
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	m := d.methods[methods]
	if m == nil {
		if m = newSlowMethods(tls, methods); m == nil {
			d.failed = "slow disk: no memory"
			return rc
		}
		d.methods[methods] = m
	}
	d.names[file] = libc.GoString(name)
	libc.AssignPtrUintptr(file, m.table)
	return rc
}

func newSlowMethods(tls *libc.TLS, methods uintptr) *slowMethods {
	var io sqlite3.Tsqlite3_io_methods
	m := &slowMethods{table: copyOf(tls, methods, unsafe.Sizeof(io))}
	if m.table == 0 {
		return nil
	}
	sync := *(*func(*libc.TLS, uintptr, int32) int32)(cFunc(word(methods + unsafe.Offsetof(io.FxSync))))
	m.slow = func(tls *libc.TLS, file uintptr, flags int32) int32 {
		d := &slowDisk
		d.mu.Lock()
		pause := d.pause
		if d.prefix == "" || d.names[file] != d.prefix+"-wal" {
			pause = 0
		}
		d.mu.Unlock()
		time.Sleep(pause)
		return sync(tls, file, flags)
	}
	libc.AssignPtrUintptr(m.table+unsafe.Offsetof(io.FxSync), funcPointer(m.slow))
	return m
}

// copyOf copies n bytes of SQLite's memory into a block that is never freed;
// 0 when there is no memory.
func copyOf(tls *libc.TLS, src, n uintptr) uintptr {
	p := sqlite3.Xsqlite3_malloc64(tls, sqlite3.Tsqlite3_uint64(n))
	if p != 0 {
		libc.Xmemcpy(tls, p, src, libc.Tsize_t(n))
	}
	return p
}

// word reads the pointer-sized value at p, an address in SQLite's memory.
func word(p uintptr) uintptr { return libc.AtomicLoadPUintptr(p) }

// The translated C code holds a function as the address of its Go func value:
// funcPointer makes one, and cFunc points at one so it can be read as a func.
func funcPointer[F any](f F) uintptr {
	return *(*uintptr)(unsafe.Pointer(&f))
}

func cFunc(p uintptr) unsafe.Pointer {
	return unsafe.Pointer(&struct{ uintptr }{p})
}
