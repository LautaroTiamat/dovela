//go:build ignore

// Command burst sends a burst of large JSON bodies to a URL from many
// clients at once, and prints what came back: the status codes, and the
// requests that got no answer. memory.sh runs it.
//
//	go run scripts/load/burst.go -u http://127.0.0.1:8080/api/v1/books -k KEY -c 200 -d 10s
//
// With -H every request also carries that many bytes of headers, for a
// server whose HTTP_MAX_HEADER_BYTES was raised.
package main

import (
	"bytes"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

// fillBytes is the size of one extra header (-H).
const fillBytes = 8000

func main() {
	url := flag.String("u", "", "URL to POST to")
	key := flag.String("k", "", "API key (X-API-Key)")
	clients := flag.Int("c", 200, "clients sending at once")
	length := flag.Duration("d", 10*time.Second, "length of the burst")
	size := flag.Int("n", 1_000_000, "bytes of the string in each body")
	headers := flag.Int("H", 0, "bytes of extra headers in each request")
	flag.Parse()
	if *url == "" {
		fmt.Fprintln(os.Stderr, "burst: -u is required")
		os.Exit(2)
	}
	fill := strings.Repeat("h", fillBytes)
	body := []byte(`{"title":"` + strings.Repeat("a", *size) + `","author":"x","isbn":"9780441172719","price_cents":1,"stock":1}`)
	client := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{MaxIdleConnsPerHost: *clients, MaxConnsPerHost: *clients}}
	var mu sync.Mutex
	got := map[string]int{}
	end := time.Now().Add(*length)
	var wg sync.WaitGroup
	for range *clients {
		wg.Go(func() {
			for time.Now().Before(end) {
				req, err := http.NewRequest(http.MethodPost, *url, bytes.NewReader(body))
				if err != nil {
					panic(err)
				}
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("X-API-Key", *key)
				for i, left := 0, *headers; left > 0; i, left = i+1, left-fillBytes {
					req.Header.Set(fmt.Sprintf("X-Fill-%d", i), fill[:min(left, fillBytes)])
				}
				res, err := client.Do(req)
				what := "no-answer"
				if err == nil {
					_, _ = io.Copy(io.Discard, res.Body)
					_ = res.Body.Close()
					what = fmt.Sprint(res.StatusCode)
				}
				mu.Lock()
				got[what]++
				mu.Unlock()
				if err != nil {
					time.Sleep(100 * time.Millisecond)
				}
			}
		})
	}
	wg.Wait()
	keys := make([]string, 0, len(got))
	for k := range got {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		fmt.Printf("%s=%d ", k, got[k])
	}
	fmt.Println()
}
