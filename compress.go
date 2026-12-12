package main

import (
	"compress/gzip"
	"context"
	"errors"
	"net/http"
	"sort"
	"sync"
	"time"
)

// Measuring what compression would save, on demand: a folder's uncompressed
// text files are sampled (up to compressFiles files, the first compressRead
// bytes of each), gzipped in memory, and the ratio applied to the folder.
// gzip is a floor: columnar formats such as Parquet usually do better.

const (
	compressFiles = 8
	compressRead  = 4 << 20
)

type compressReport struct {
	Cont       string  `json:"cont"`
	Path       string  `json:"path"`
	Files      int     `json:"files"`      // sampled
	ReadBytes  int64   `json:"readBytes"`  // read to sample
	GzipBytes  int64   `json:"gzipBytes"`  // the sample, gzipped
	Ratio      float64 `json:"ratio"`      // gzipped / raw
	TextBytes  int64   `json:"textBytes"`  // the folder's text files
	TextFiles  int64   `json:"textFiles"`  //
	SavedBytes int64   `json:"savedBytes"` // estimated, at the measured ratio
	Millis     int64   `json:"millis"`
}

type byteCounter struct{ n int64 }

func (w *byteCounter) Write(p []byte) (int, error) { w.n += int64(len(p)); return len(p), nil }

// measureCompression samples the text files directly in folder n.
func measureCompression(ctx context.Context, c *blobClient, n *node, ix *blobIndex) (*compressReport, error) {
	t0 := time.Now()
	rep := &compressReport{Cont: n.cont, Path: n.path()}
	type file struct {
		name string
		size int64
	}
	var files []file
	var buf []byte
	eachFile(n, ix, &buf, func(name string, size, mod int64) {
		if textDataExts[extOf(name)] {
			files = append(files, file{name, size})
			rep.TextBytes += size
			rep.TextFiles++
		}
	}, false)
	if len(files) == 0 {
		return nil, errors.New("no uncompressed text files directly in this folder")
	}
	// Spread the sample over the folder: every k-th file by name, skipping empties.
	sort.Slice(files, func(i, j int) bool { return files[i].name < files[j].name })
	var pick []file
	step := max(1, len(files)/compressFiles)
	for i := 0; i < len(files) && len(pick) < compressFiles; i += step {
		if files[i].size > 0 {
			pick = append(pick, files[i])
		}
	}
	prefix := n.prefix
	var mu sync.Mutex
	var wg sync.WaitGroup
	var firstErr error
	for _, f := range pick {
		wg.Add(1)
		go func(f file) {
			defer wg.Done()
			b, _, _, err := c.rangeRead(ctx, n.cont, prefix+f.name, 0, min(f.size, compressRead))
			if err != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = err
				}
				mu.Unlock()
				return
			}
			cw := &byteCounter{}
			zw := gzip.NewWriter(cw)
			zw.Write(b)
			zw.Close()
			mu.Lock()
			rep.Files++
			rep.ReadBytes += int64(len(b))
			rep.GzipBytes += cw.n
			mu.Unlock()
		}(f)
	}
	wg.Wait()
	if rep.Files == 0 {
		if firstErr != nil {
			return nil, firstErr
		}
		return nil, errors.New("nothing to sample")
	}
	rep.Ratio = float64(rep.GzipBytes) / float64(rep.ReadBytes)
	rep.SavedBytes = int64(float64(rep.TextBytes) * (1 - rep.Ratio))
	rep.Millis = time.Since(t0).Milliseconds()
	return rep, nil
}

func (a *app) apiCompress(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	a.mu.RLock()
	res, conn := a.res, a.conn
	var n *node
	var ix *blobIndex
	if res != nil {
		n, _ = find(res.root, q.Get("cont"), q.Get("path"))
		ix = res.idx
	}
	a.mu.RUnlock()
	if res == nil || conn == nil || conn.client == nil {
		fail(w, 400, errNoScan)
		return
	}
	if n == nil {
		fail(w, 404, errors.New("no such folder in the scan"))
		return
	}
	if ix != nil && ix.bad.Load() {
		ix = nil
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	rep, err := measureCompression(ctx, conn.client, n, ix)
	if err != nil {
		fail(w, 502, explain(err))
		return
	}
	writeJSONResp(w, rep)
}
