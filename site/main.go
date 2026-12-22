// Command site builds the Dovela website: the official documentation in
// English and Spanish, generated from the documents of this repository, with a
// home page built from the READMEs, the changelog, the integrations and the
// diagrams Dovela draws of examples/bookstore.
//
// Every page is written as static HTML (search engines and readers without
// JavaScript get the whole content); site.js turns them into a single-page app
// with in-place navigation, view transitions, prefetching and a search.
//
// Run it from this directory, which is a module of its own so its
// dependencies never reach the framework's:
//
//	go run .                       # writes _site/
//	go run . -serve :8000          # writes _site/ and serves it at http://localhost:8000/dovela/
//	go run . -check                # what CI runs: builds into a temporary directory and checks it
//
// The build fails when a link of a document does not resolve, when a link or
// an anchor of the generated pages points to nothing, or when an integration
// or an example of the repository has no description here (text.go).
package main

import (
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

var (
	outDir  = flag.String("out", "_site", "directory to write the website to")
	rootDir = flag.String("root", "..", "root of the repository")
	baseURL = flag.String("base", "https://lautarotiamat.github.io/dovela/", "absolute URL the website is published at")
	repoURL = flag.String("repo", "https://github.com/LautaroTiamat/dovela", "URL of the repository")
	refName = flag.String("ref", "main", "branch, tag or commit that links to the repository point at")
	cname   = flag.String("cname", "", "custom domain to write to CNAME (GitHub Pages)")
	analyze = flag.String("analytics", "", "token of Cloudflare Web Analytics; empty: no analytics")
	serve   = flag.String("serve", "", "after building, serve the website at this address (for example :8000)")
	check   = flag.Bool("check", false, "build into a temporary directory, check it and remove it")
)

func main() {
	flag.Parse()
	log.SetFlags(0)
	out := *outDir
	if *check {
		tmp, err := os.MkdirTemp("", "dovela-site-")
		if err != nil {
			log.Fatal(err)
		}
		defer os.RemoveAll(tmp)
		out = tmp
	}
	start := time.Now()
	s, err := build(config{root: *rootDir, out: out, base: *baseURL, repo: *repoURL, ref: *refName, cname: *cname, analytics: *analyze})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("site: %d pages in %s, links and anchors resolve (%s)\n", s.pages, out, time.Since(start).Round(time.Millisecond))
	if *serve != "" && !*check {
		u, _ := url.Parse(*baseURL)
		prefix := strings.TrimSuffix(u.Path, "/")
		fmt.Printf("site: serving at http://localhost%s%s/\n", strings.TrimPrefix(*serve, "0.0.0.0"), prefix)
		fs := http.StripPrefix(prefix, notFound(out, http.FileServer(http.Dir(out))))
		srv := &http.Server{Addr: *serve, Handler: fs, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: time.Minute}
		log.Fatal(srv.ListenAndServe())
	}
}

// notFound answers a missing page with 404.html, as GitHub Pages does.
func notFound(dir string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := filepath.Join(dir, filepath.FromSlash(strings.TrimPrefix(cleanPath(r.URL.Path), "/")))
		if _, err := os.Stat(p); errors.Is(err, os.ErrNotExist) {
			body, err := os.ReadFile(filepath.Join(dir, "404.html"))
			if err == nil {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write(body)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func cleanPath(p string) string {
	if p == "" {
		return "/"
	}
	return filepath.ToSlash(filepath.Clean("/" + p))
}
