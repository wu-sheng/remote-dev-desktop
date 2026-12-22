package usage

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"time"
)

var bedrockRegion = regexp.MustCompile(`^[a-z]{2}-[a-z]+-[0-9]+$`)

// BedrockStatus only contains public model metadata and account-level estimates.
// All credential, grant and AWS account identifiers stay outside this report.
type BedrockStatus struct {
	CanRefresh bool           `json:"can_refresh,omitempty"`
	Connection string         `json:"connection"`
	Catalog    []BedrockModel `json:"models,omitempty"`
	Credits    *struct {
		AWS     string `json:"aws_usd"`
		Bedrock string `json:"bedrock_usd"`
	} `json:"credits,omitempty"`
}

type BedrockModel struct {
	Name     string   `json:"name"`
	Provider string   `json:"provider"`
	ID       string   `json:"id"`
	Status   string   `json:"status"`
	Profiles []string `json:"profiles,omitempty"`
}

// bedrockCatalog reads the last check from scripts/check-bedrock.py.
// No keys or AWS credentials are needed by the desktop process.
func bedrockCatalog(home string) *Account {
	path := filepath.Join(home, ".local", "state", "remote-dev-desktop", "bedrock-catalog.json")
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return nil
	}
	var check struct {
		BedrockStatus
		PersonalDefault bool      `json:"personal_default"`
		Region          string    `json:"region"`
		Models          *int      `json:"anthropic_models"`
		At              time.Time `json:"checked_at"`
	}
	data, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(data, &check) != nil || !bedrockRegion.MatchString(check.Region) ||
		check.At.IsZero() || check.Models == nil || *check.Models < 0 {
		return nil
	}
	acc := &Account{
		ID: "aws-bedrock", Agent: "bedrock", Label: "Amazon Bedrock", Detail: check.Region,
		Quota: &Quota{
			Billing: "api", Source: "Bedrock model catalog", FetchedAt: check.At, AsOf: &check.At,
			Note: fmt.Sprintf("%d Anthropic models listed. Inference untested. Costs require AWS billing access.", *check.Models),
		},
	}
	if check.PersonalDefault {
		acc.Tool = "bedrock"
		acc.Detail = "Personal AWS"
		acc.Quota.Profile = "default"
		acc.Quota.Region = check.Region
	}
	check.CanRefresh = false // Only the installed unit can enable refresh.
	switch check.Connection {
	case "connected":
		if len(check.Catalog) == 0 {
			return nil
		}
		// Keep the full diagnostic snapshot local. The page lists only models
		// with a usable on-demand ID or an active inference profile.
		available := check.Catalog[:0]
		for _, model := range check.Catalog {
			if model.ID != "" && (model.Status == "On demand" ||
				(model.Status == "Inference profile" && len(model.Profiles) > 0)) {
				available = append(available, model)
			}
		}
		check.Catalog = available
		if !check.PersonalDefault {
			check.Credits = nil
		}
		acc.Bedrock = &check.BedrockStatus
		acc.Quota.Note = "Access checks only. Inference untested."
	case "failed":
		acc.Bedrock = &BedrockStatus{Connection: "failed"}
		acc.Quota.Note = "Catalog unreachable. Verify the key and run bedrock check."
	}
	if acc.Bedrock != nil && check.PersonalDefault {
		fi, err := os.Stat(filepath.Join(home, ".config/systemd/user/desktop-bedrock-check.service"))
		acc.Bedrock.CanRefresh = err == nil && fi.Mode().IsRegular()
	}
	return acc
}

// Only a local, explicitly installed unit can run the check. No credentials,
// shell arguments, model IDs or endpoint URLs pass through the browser.
func (s *Service) refreshBedrock(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Bedrock-Check") != "1" {
		http.Error(w, "Missing check header", http.StatusForbidden)
		return
	}
	s.mu.RLock()
	enabled := s.bedrock != nil && s.bedrock.Bedrock != nil && s.bedrock.Bedrock.CanRefresh
	s.mu.RUnlock()
	if !enabled {
		http.NotFound(w, r)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "systemctl", "--user", "start", "--no-block", "desktop-bedrock-check.service")
	if err := cmd.Run(); err != nil {
		http.Error(w, "Cannot start Bedrock check", http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}
