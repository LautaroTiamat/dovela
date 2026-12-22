//go:build ignore

// Command summary prints the results of SARIF files (gosec, CodeQL) and
// compares them with a baseline of results already reviewed. It exits with
// status 1 when a result is not in the baseline. security.sh and the gosec
// job of CI run it:
//
//	go run summary.go -baseline baseline.txt [-root dir] file.sarif 'dir/*.sarif'...
//
// -root is the directory the tools analyzed, which absolute paths in the
// results start with; /work and /src, the copies security.sh analyzes, are
// always removed.
//
// A baseline line is "tool rule path # reason": the tool as SARIF names it
// in lower case (gosec, codeql), the rule ID, and the file relative to the
// repository root. Lines are compared without line numbers, so code that
// moves keeps its entry; a new result of the same rule in the same file
// does too, which is why each reason must hold for the whole file.
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type sarif struct {
	Runs []struct {
		Tool struct {
			Driver struct {
				Name  string `json:"name"`
				Rules []struct {
					ID         string `json:"id"`
					Properties struct {
						Severity string `json:"security-severity"`
					} `json:"properties"`
				} `json:"rules"`
			} `json:"driver"`
		} `json:"tool"`
		Results []struct {
			RuleID  string `json:"ruleId"`
			Level   string `json:"level"`
			Message struct {
				Text string `json:"text"`
			} `json:"message"`
			Locations []struct {
				Physical struct {
					Artifact struct {
						URI string `json:"uri"`
					} `json:"artifactLocation"`
					Region struct {
						StartLine int `json:"startLine"`
					} `json:"region"`
				} `json:"physicalLocation"`
			} `json:"locations"`
		} `json:"results"`
	} `json:"runs"`
}

func main() {
	baselinePath := flag.String("baseline", "", "file of reviewed results")
	root := flag.String("root", "", "directory of the repository the tools analyzed")
	flag.Parse()
	baseline, err := readBaseline(*baselinePath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	var files []string
	for _, p := range flag.Args() {
		m, err := filepath.Glob(p)
		if err != nil || len(m) == 0 {
			fmt.Fprintf(os.Stderr, "no file matches %s\n", p)
			os.Exit(2)
		}
		files = append(files, m...)
	}
	seen := map[string]bool{}
	printed := map[string]bool{} // the same result from several files
	tools := map[string]bool{}
	total, fresh := 0, 0
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		var doc sarif
		if err := json.Unmarshal(b, &doc); err != nil {
			fmt.Fprintf(os.Stderr, "%s: %v\n", f, err)
			os.Exit(2)
		}
		for _, run := range doc.Runs {
			tool := strings.ToLower(run.Tool.Driver.Name)
			tools[tool] = true
			severity := map[string]string{}
			for _, r := range run.Tool.Driver.Rules {
				severity[r.ID] = r.Properties.Severity
			}
			for _, r := range run.Results {
				path, line := "?", 0
				if len(r.Locations) > 0 {
					path = relative(r.Locations[0].Physical.Artifact.URI, *root)
					line = r.Locations[0].Physical.Region.StartLine
				}
				key := tool + " " + r.RuleID + " " + path
				if at := fmt.Sprintf("%s:%d", key, line); printed[at] {
					continue
				} else {
					printed[at] = true
				}
				mark := "    "
				if _, ok := baseline[key]; ok {
					seen[key] = true
				} else {
					mark = "NEW "
					fresh++
				}
				total++
				msg, _, _ := strings.Cut(r.Message.Text, "\n")
				if len(msg) > 140 {
					msg = msg[:140] + "…"
				}
				level := r.Level
				if s := severity[r.RuleID]; s != "" {
					level += " " + s
				}
				fmt.Printf("%s%s %s [%s] %s:%d %s\n", mark, tool, r.RuleID, strings.TrimSpace(level), path, line, msg)
			}
		}
	}
	var stale []string
	for key := range baseline {
		tool, _, _ := strings.Cut(key, " ")
		if tools[tool] && !seen[key] {
			stale = append(stale, key)
		}
	}
	slices.Sort(stale)
	for _, key := range stale {
		fmt.Printf("gone %s (in the baseline, not found any more: remove it)\n", key)
	}
	fmt.Printf("%d results, %d already reviewed, %d new\n", total, total-fresh, fresh)
	if fresh > 0 {
		fmt.Println("Review each NEW result: fix it, or add it to scripts/security/baseline.txt with the reason it is safe.")
		os.Exit(1)
	}
}

// relative turns a result's location into a path from the repository root.
func relative(uri, root string) string {
	uri = strings.TrimPrefix(uri, "file://")
	prefixes := []string{"/work/", "/src/"}
	if root != "" {
		prefixes = append([]string{strings.TrimSuffix(filepath.ToSlash(root), "/") + "/"}, prefixes...)
	}
	for _, prefix := range prefixes {
		if rest, ok := strings.CutPrefix(uri, prefix); ok {
			return rest
		}
	}
	return uri
}

func readBaseline(path string) (map[string]string, error) {
	entries := map[string]string{}
	if path == "" {
		return entries, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	for n := 1; s.Scan(); n++ {
		line, reason, _ := strings.Cut(s.Text(), "#")
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if len(fields) != 3 || strings.TrimSpace(reason) == "" {
			return nil, fmt.Errorf("%s:%d: want \"tool rule path # reason\"", path, n)
		}
		entries[strings.Join(fields, " ")] = strings.TrimSpace(reason)
	}
	return entries, s.Err()
}
