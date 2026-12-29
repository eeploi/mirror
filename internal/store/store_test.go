package store

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// The S3 client sends what R2 expects: path-style keys, Cache-Control, and a copy source.
func TestS3Store(t *testing.T) {
	var mu sync.Mutex
	var got []*http.Request
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		got, bodies = append(got, r), append(bodies, string(b))
		mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Query().Get("list-type") == "2":
			io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><ListBucketResult><Name>b</Name><IsTruncated>false</IsTruncated>`+
				`<Contents><Key>nginx/pool/a+b.deb</Key><Size>3</Size><ETag>"900150983cd24fb0d6963f7d28e17f72"</ETag></Contents></ListBucketResult>`)
		case r.Method == http.MethodGet:
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>NoSuchKey</Code><Message>no</Message></Error>`)
		case r.Header.Get("X-Amz-Copy-Source") != "":
			io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><CopyObjectResult><ETag>"x"</ETag></CopyObjectResult>`)
		}
	}))
	defer srv.Close()
	st := newS3Store(srv.URL, "mirror-eeloo-org", "id", "secret", "")
	ctx := context.Background()

	if err := st.Put(ctx, "nginx/pool/a+b.deb", strings.NewReader("abc"), 3, "application/vnd.debian.binary-package", CacheImmutable); err != nil {
		t.Fatal(err)
	}
	put := got[0]
	if put.Method != http.MethodPut || put.URL.EscapedPath() != "/mirror-eeloo-org/nginx/pool/a%2Bb.deb" ||
		put.Header.Get("Cache-Control") != CacheImmutable || bodies[0] != "abc" || put.Header.Get("X-Amz-Checksum-Crc32") != "" {
		t.Errorf("put: %s %s %v %q", put.Method, put.URL.EscapedPath(), put.Header, bodies[0])
	}
	objs, err := st.List(ctx, "nginx/")
	if err != nil || objs["nginx/pool/a+b.deb"] != (Object{3, "900150983cd24fb0d6963f7d28e17f72"}) {
		t.Errorf("list: %v %+v", err, objs)
	}
	if _, err := st.Get(ctx, "nginx/dists/resolute/InRelease"); err != ErrNotFound {
		t.Errorf("get: %v", err)
	}
	if err := st.Copy(ctx, "snapshots/nginx/x/dists/resolute/InRelease", "nginx/dists/resolute/InRelease", "application/octet-stream", CacheNone); err != nil {
		t.Fatal(err)
	}
	cp := got[len(got)-1]
	if cp.Header.Get("X-Amz-Copy-Source") != "mirror-eeloo-org/snapshots/nginx/x/dists/resolute/InRelease" ||
		cp.Header.Get("X-Amz-Metadata-Directive") != "REPLACE" || cp.Header.Get("Cache-Control") != CacheNone {
		t.Errorf("copy: %v", cp.Header)
	}
}
