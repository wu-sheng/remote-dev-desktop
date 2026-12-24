package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strings"
	"time"
)

// The canonical collection holds complete approved documents. The search
// collection holds disposable vectors. Schedules use the same approved record store.
const records = "memory_records_v1"
const passages = "memory_search_minilm_v1"

type object = map[string]any
type document struct {
	Path string `json:"path"`
	Text string `json:"text"`
}
type database struct {
	url, key string
	client   *http.Client
}

func (db database) call(method, path string, body any, result any) error {
	var data []byte
	var err error
	if body != nil {
		data, err = json.Marshal(body)
		if err != nil {
			return err
		}
	}
	req, err := http.NewRequest(method, db.url+"/collections/"+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("api-key", db.key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := db.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("Qdrant %s %s: %s", method, path, resp.Status)
	}
	if result == nil {
		_, err = io.Copy(io.Discard, resp.Body)
		return err
	}
	return json.NewDecoder(resp.Body).Decode(result)
}

func (db database) ensure(collection string, vectors object) (bool, error) {
	var state struct{ Result struct{ Exists bool } }
	if err := db.call("GET", collection+"/exists", nil, &state); err != nil {
		return false, err
	}
	if state.Result.Exists {
		return false, nil
	}
	return true, db.call("PUT", collection, object{"vectors": vectors}, nil)
}

func pointID(key string) string {
	// Qdrant accepts a UUID in compact hexadecimal form.
	return fmt.Sprintf("%x", sha256.Sum256([]byte(key)))[:32]
}

var name = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,79}$`)
var repoName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,99}/[a-zA-Z0-9][a-zA-Z0-9_.-]{0,99}$`)
var jobFile = regexp.MustCompile(`^(sw-cve-fixer|sw-gha-watcher|sw-graalvm-sync|memory-audit|cleanup)/(JOB|RUNBOOK|WATCH)\.md$`)

func knowledgePath(path string) bool {
	scope, id, ok := strings.Cut(strings.TrimPrefix(path, "knowledge/"), "/")
	if !ok || !strings.HasPrefix(path, "knowledge/") || !strings.HasSuffix(id, ".md") {
		return false
	}
	if scope != "global" {
		owner := scope
		var repo string
		repo, id, ok = strings.Cut(id, "/")
		if !ok || !repoName.MatchString(owner+"/"+repo) {
			return false
		}
	}
	return name.MatchString(strings.TrimSuffix(id, ".md"))
}

func (db database) save(doc document) error { return db.saveAll([]document{doc}) }

func (db database) saveAll(docs []document) error {
	points := make([]object, 0, len(docs))
	for _, d := range docs {
		if err := validateDocument(d); err != nil {
			return fmt.Errorf("%s: %w", d.Path, err)
		}
		points = append(points, object{"id": pointID(d.Path), "vector": object{}, "payload": d})
	}
	if len(points) == 0 {
		return nil
	}
	return db.call("PUT", records+"/points?wait=true", object{"points": points}, nil)
}

func (db database) removeApproved(removals []proposal) error {
	if len(removals) == 0 {
		return nil
	}
	ids := make([]string, 0, len(removals))
	for _, p := range removals {
		if p.Action != "remove" || p.validate() != nil {
			return errors.New("invalid record removal")
		}
		ids = append(ids, pointID(p.Path))
	}
	return db.call("POST", records+"/points/delete?wait=true", object{"points": ids}, nil)
}

func (db database) documents() (map[string]string, error) {
	docs := map[string]string{}
	var offset any
	for {
		var page struct {
			Result struct {
				Points []struct{ Payload document }
				Next   any `json:"next_page_offset"`
			}
		}
		if err := db.call("POST", records+"/points/scroll", object{"with_payload": true, "limit": 100, "offset": offset}, &page); err != nil {
			return nil, err
		}
		for _, p := range page.Result.Points {
			if !knowledgePath(p.Payload.Path) && !schedulePath(p.Payload.Path) {
				return nil, errors.New("invalid record path")
			}
			docs[p.Payload.Path] = p.Payload.Text
		}
		offset = page.Result.Next
		if offset == nil {
			return docs, nil
		}
	}
}

func embed(texts []string) ([][]float32, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/python3", "-I", "/opt/ai-memory/embed.py")
	data, err := json.Marshal(texts)
	if err != nil {
		return nil, err
	}
	cmd.Stdin = bytes.NewReader(data)
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("embedding: %w", err)
	}
	var vectors [][]float32
	if err = json.Unmarshal(out, &vectors); err != nil {
		return nil, err
	}
	if len(vectors) != len(texts) {
		return nil, errors.New("incomplete embedding batch")
	}
	return vectors, nil
}

func split(text string) []string {
	var parts []string
	for rest := []rune(text); len(rest) > 0; {
		end := min(600, len(rest))
		if end < len(rest) {
			for j := end - 1; j > 300; j-- {
				if rest[j] == '\n' {
					end = j + 1
					break
				}
			}
		}
		parts = append(parts, string(rest[:end]))
		if end == len(rest) {
			break
		}
		rest = rest[end-60:]
	}
	return parts
}

func equal(field, value string) object { return object{"key": field, "match": object{"value": value}} }

func (db database) index(docs map[string]string, revision string) error {
	var chunks []document
	var paths []string
	for path := range docs {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for _, path := range paths {
		for _, text := range split(docs[path]) {
			chunks = append(chunks, document{path, text})
		}
	}
	for start := 0; start < len(chunks); start += 128 {
		var texts []string
		batch := chunks[start:min(start+128, len(chunks))]
		for _, d := range batch {
			texts = append(texts, d.Path+"\n"+d.Text)
		}
		vectors, err := embed(texts)
		if err != nil {
			return err
		}
		var points []object
		for i, d := range batch {
			points = append(points, object{"id": pointID(fmt.Sprintf("%s:%d", revision, start+i)), "vector": vectors[i],
				"payload": object{"path": d.Path, "text": d.Text, "revision": revision}})
		}
		if err = db.call("PUT", passages+"/points?wait=true", object{"points": points}, nil); err != nil {
			return err
		}
	}
	return nil
}

func (db database) search(query, revision string, paths []string) ([]document, error) {
	if len(paths) == 0 {
		return []document{}, nil
	}
	vectors, err := embed([]string{query})
	if err != nil {
		return nil, err
	}
	var matches struct {
		Result struct{ Points []struct{ Payload document } }
	}
	filter := object{"must": []object{equal("revision", revision), {"key": "path", "match": object{"any": paths}}}}
	err = db.call("POST", passages+"/points/query", object{"query": vectors[0], "limit": 6, "filter": filter, "with_payload": true}, &matches)
	if err != nil {
		return nil, err
	}
	var docs []document
	for _, p := range matches.Result.Points {
		docs = append(docs, p.Payload)
	}
	return docs, nil
}
