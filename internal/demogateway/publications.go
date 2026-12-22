package demogateway

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Only publications persist. Rebuild URLs, proxies and contexts on startup. Never
// serialize grants, cookies or a cached running status.
type publication struct {
	ID           string       `json:"id"`
	Registration registration `json:"registration"`
	Pin          Socket       `json:"pin"`
}

type catalog struct {
	Version int           `json:"version"`
	Origin  string        `json:"origin"`
	BootID  string        `json:"boot_id"`
	Sites   []publication `json:"sites"`
}

const catalogLimit = maxDemos * (64 << 10)

func (g *Gateway) restore() error {
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err == nil {
		g.bootID = strings.TrimSpace(string(boot))
	}
	path := g.store.publications
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() || !ownedByMe(fi) || fi.Mode().Perm()&0077 != 0 || fi.Size() > catalogLimit {
		return fmt.Errorf("unsafe publication file %s", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !os.SameFile(fi, info) {
		return errors.New("publication file changed")
	}
	var c catalog
	dec := json.NewDecoder(io.LimitReader(f, catalogLimit+1))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF || c.Version != 1 || c.Origin != g.siteOrigin || c.Sites == nil || len(c.Sites) > maxDemos {
		return errors.New("invalid publication catalog or site origin")
	}
	seen := map[[3]string]bool{}
	for _, site := range c.Sites {
		r := site.Registration
		if err := checkRegistration(r); err != nil {
			return err
		}
		if !idPattern.MatchString(site.ID) || g.demos[site.ID] != nil {
			return errors.New("invalid or duplicate publication id")
		}
		if r.Environment != "" {
			claim, err := g.checkReservationLocked(r)
			if err != nil {
				return err
			}
			if claim || g.envs[r.Environment] != nil {
				return fmt.Errorf("unreserved or duplicate environment %s", r.Environment)
			}
		} else {
			key := [3]string{r.Name, r.Session, r.Root}
			if seen[key] {
				return errors.New("duplicate publication")
			}
			seen[key] = true
		}
		// Socket inodes are meaningful only within a boot. Keep the link offline if
		// the server changed, even when its replacement has the same port and UID.
		var pin Socket
		if g.bootID != "" && g.bootID == c.BootID && site.Pin.Inode != 0 {
			if current, err := g.checkTarget(r.Port); err == nil && current == site.Pin {
				pin = current
			}
		}
		g.attach(g.makeDemo(site.ID, r, pin))
	}
	return nil
}

// saveLocked commits the proposed change before it becomes visible to callers.
// A failed write leaves the previous catalog and live routes untouched.
func (g *Gateway) saveLocked(drop, add *demo) error {
	if g.store == nil {
		return nil
	}
	ds := make([]*demo, 0, len(g.demos)+1)
	for _, d := range g.demos {
		if d != drop {
			ds = append(ds, d)
		}
	}
	if add != nil {
		ds = append(ds, add)
	}
	sort.Slice(ds, func(i, j int) bool { return ds[i].seq < ds[j].seq })
	c := catalog{Version: 1, Origin: g.siteOrigin, BootID: g.bootID, Sites: make([]publication, 0, len(ds))}
	for _, d := range ds {
		r := registration{Name: d.Name, Session: d.Session, SessionName: d.SessionName, Root: d.Root,
			Branch: d.Branch, Environment: d.Environment, Project: d.project, Port: d.Port}
		c.Sites = append(c.Sites, publication{ID: d.ID, Registration: r, Pin: d.pin})
	}
	if err := g.writeCatalog(c); err != nil {
		g.log.Error("saving publications", "error", err)
		return storeError{"cannot save published sites"}
	}
	return nil
}

func (g *Gateway) writeCatalog(c catalog) error {
	path := g.store.publications
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".publications-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(c)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	// Once renamed, the new catalog is committed even if the directory sync fails.
	parent, err := os.Open(dir)
	if err == nil {
		err = parent.Sync()
		parent.Close()
	}
	if err != nil {
		g.log.Warn("syncing publication directory", "error", err)
	}
	return nil
}
