package fake

import (
	"context"
	"crypto/md5"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/eeploi/mirror/internal/store"
)

// Store is a bucket in memory that remembers the order of writes.
type Store struct {
	mu     sync.Mutex
	Objs   map[string]Obj
	Writes []string
}

type Obj struct {
	Data                      []byte
	ContentType, CacheControl string
}

func NewStore() *Store { return &Store{Objs: map[string]Obj{}} }

func (m *Store) Put(_ context.Context, key string, body io.ReadSeeker, size int64, contentType, cacheControl string) error {
	data, err := io.ReadAll(body)
	if err != nil {
		return err
	}
	if int64(len(data)) != size {
		return fmt.Errorf("put %s: %d bytes, said %d", key, len(data), size)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Objs[key] = Obj{data, contentType, cacheControl}
	m.Writes = append(m.Writes, key)
	return nil
}

func (m *Store) Get(_ context.Context, key string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	o, ok := m.Objs[key]
	if !ok {
		return nil, store.ErrNotFound
	}
	return o.Data, nil
}

func (m *Store) List(_ context.Context, prefix string) (map[string]store.Object, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]store.Object{}
	for k, o := range m.Objs {
		if strings.HasPrefix(k, prefix) {
			out[k] = store.Object{Size: int64(len(o.Data)), ETag: fmt.Sprintf("%x", md5.Sum(o.Data))}
		}
	}
	return out, nil
}

func (m *Store) Copy(_ context.Context, from, to, contentType, cacheControl string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	o, ok := m.Objs[from]
	if !ok {
		return store.ErrNotFound
	}
	m.Objs[to] = Obj{o.Data, contentType, cacheControl}
	m.Writes = append(m.Writes, to)
	return nil
}

// Data is a key's content, or nil.
func (m *Store) Data(key string) []byte {
	b, _ := m.Get(context.Background(), key)
	return b
}
