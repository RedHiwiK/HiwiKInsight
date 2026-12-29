package server

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/RedHiwiK/HiwiKInsight/internal/auth"
	"github.com/RedHiwiK/HiwiKInsight/internal/config"
)

// A nil field inherits its deployment default. An explicit empty list overrides it.
type appPreferences struct {
	Order    []string `json:"app_order,omitzero"`
	Followed []string `json:"followed_apps,omitzero"`
}

type appOrderUpdate struct {
	appPreferences
	resetOrder, resetFollows bool
}

// Keep account preferences outside the database accessible to read-only SQL queries.
func appOrderHandler(cfg *config.Config, au *auth.Auth) http.HandlerFunc {
	// Tabs share a session cookie. Bind edits to the account that supplied the
	// original order, without exposing usernames or a stable identifier.
	accounts := make(map[string]string)
	if au.Disabled {
		accounts["local"] = rand.Text()
	} else {
		for _, u := range cfg.Dashboard.Users {
			accounts[u.Username] = rand.Text()
		}
	}
	known := make(map[string]bool, len(cfg.Apps))
	bundles := make([]string, 0, len(cfg.Apps))
	for _, app := range cfg.Apps {
		known[app.BundleID] = true
		bundles = append(bundles, app.BundleID)
	}
	defaults := func(keys []string) []string {
		if keys == nil {
			keys = cfg.Dashboard.PinnedApps
		}
		ids := make([]string, 0, len(keys))
		for _, key := range keys {
			if app, ok := cfg.AppByKey(key); ok {
				ids = append(ids, app.BundleID)
			}
		}
		return ids
	}
	defaultOrder := defaults(cfg.Dashboard.AppOrder)
	defaultFollows := defaults(cfg.Dashboard.FollowedApps)
	dir := filepath.Join(cfg.DataDir, "app-order")
	var writeMu sync.Mutex
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("Content-Type", "application/json")
		fail := func(status int, msg string) {
			w.WriteHeader(status)
			json.NewEncoder(w).Encode(map[string]string{"error": msg})
		}
		user := au.User(r)
		account := accounts[user]
		if user == "" || account == "" {
			fail(http.StatusUnauthorized, "unauthorized")
			return
		}
		// Usernames may contain path separators. A signed-in user named "local"
		// must also stay separate from the unauthenticated loopback identity.
		file := "local.json"
		if !au.Disabled {
			file = fmt.Sprintf("%x.json", sha256.Sum256([]byte(user)))
		}
		var update appOrderUpdate
		if r.Method == http.MethodPut {
			mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if err != nil || mediaType != "application/json" || len(r.Header.Values("Content-Type")) != 1 {
				fail(http.StatusUnsupportedMediaType, "expected application/json")
				return
			}
			if values := r.Header.Values("X-App-Order-Account"); len(values) != 1 || values[0] != account {
				fail(http.StatusConflict, "reload the current account's app order before saving")
				return
			}
			var ok bool
			update, ok = decodeAppOrder(http.MaxBytesReader(w, r.Body, 128<<10), known)
			if !ok {
				fail(http.StatusBadRequest, "expected a complete app_order, a followed_apps subset, or a reset")
				return
			}
		}

		// Serialize only the read-modify-write step. Two tabs can edit different
		// fields without overwriting each other's changes.
		prefs, err := func() (appPreferences, error) {
			if r.Method == http.MethodPut {
				writeMu.Lock()
				defer writeMu.Unlock()
			}
			path := filepath.Join(dir, "v2", file)
			prefs, err := loadAppOrder(path, filepath.Join(dir, file))
			if err != nil {
				return prefs, err
			}
			removed := func(id string) bool { return !known[id] }
			prefs.Order = slices.DeleteFunc(prefs.Order, removed)
			prefs.Followed = slices.DeleteFunc(prefs.Followed, removed)
			if r.Method == http.MethodPut {
				if update.Order != nil || update.resetOrder {
					prefs.Order = update.Order
				}
				if update.Followed != nil || update.resetFollows {
					prefs.Followed = update.Followed
				}
				err = saveAppOrder(path, prefs)
			}
			return prefs, err
		}()
		if err != nil {
			fail(http.StatusInternalServerError, "could not access app preferences")
			return
		}

		order, followed := prefs.Order, prefs.Followed
		if order == nil {
			order = defaultOrder
		}
		if followed == nil {
			followed = defaultFollows
		}
		json.NewEncoder(w).Encode(map[string]any{
			"account": account, "app_order": completeAppOrder(order, bundles), "followed_apps": followed,
			"order_customized": prefs.Order != nil, "follows_customized": prefs.Followed != nil,
			"pinned_apps": followed, "customized": prefs.Order != nil || prefs.Followed != nil,
		})
	}
}

// A saved order can predate newly configured apps. Never append into a shared default.
func completeAppOrder(prefix, bundles []string) []string {
	order := make([]string, 0, len(bundles))
	seen := make(map[string]bool, len(prefix))
	for _, ids := range [][]string{prefix, bundles} {
		for _, id := range ids {
			if !seen[id] {
				order = append(order, id)
				seen[id] = true
			}
		}
	}
	return order
}

// Preserve the array file for rollback. Even a full reset saves an empty object
// in v2 so the previous selections cannot reappear after the next restart.
func loadAppOrder(path, legacy string) (appPreferences, error) {
	var prefs appPreferences
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		data, err = os.ReadFile(legacy)
		if errors.Is(err, os.ErrNotExist) {
			return prefs, nil
		}
		if err != nil {
			return prefs, err
		}
		var pins []string
		if json.Unmarshal(data, &pins) != nil || pins == nil {
			return prefs, errors.New("invalid legacy app order")
		}
		return appPreferences{Order: pins, Followed: slices.Clone(pins)}, nil
	}
	if err != nil {
		return prefs, err
	}
	err = json.Unmarshal(data, &prefs)
	return prefs, err
}

// Accept each list at most once, or a single reset or legacy command.
func decodeAppOrder(body io.Reader, known map[string]bool) (appOrderUpdate, bool) {
	var update appOrderUpdate
	d := json.NewDecoder(body)
	if start, err := d.Token(); err != nil || start != json.Delim('{') {
		return update, false
	}
	for d.More() {
		field, err := d.Token()
		if err != nil {
			return update, false
		}
		switch field {
		case "app_order", "followed_apps", "pinned_apps":
			var ids []string
			if d.Decode(&ids) != nil || ids == nil {
				return update, false
			}
			seen := make(map[string]bool, len(ids))
			for _, id := range ids {
				if !known[id] || seen[id] {
					return update, false
				}
				seen[id] = true
			}
			switch field {
			case "app_order":
				if update.Order != nil || len(ids) != len(known) {
					return update, false
				}
				update.Order = ids
			case "followed_apps":
				if update.Followed != nil {
					return update, false
				}
				update.Followed = ids
			case "pinned_apps":
				if update.Order != nil || update.Followed != nil || d.More() {
					return update, false
				}
				update.Order, update.Followed = ids, ids
			}
		case "reset_order", "reset_follows", "reset":
			var reset bool
			if update.Order != nil || update.Followed != nil || d.Decode(&reset) != nil || !reset || d.More() {
				return update, false
			}
			update.resetOrder = field != "reset_follows"
			update.resetFollows = field != "reset_order"
		default:
			return update, false
		}
	}
	if end, err := d.Token(); err != nil || end != json.Delim('}') {
		return update, false
	}
	_, err := d.Token()
	return update, err == io.EOF && (update.Order != nil || update.Followed != nil || update.resetOrder || update.resetFollows)
}

func saveAppOrder(path string, prefs appPreferences) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	// A same-directory rename publishes one complete 0600 file, even for concurrent saves.
	f, err := os.CreateTemp(dir, ".order-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err := errors.Join(json.NewEncoder(f).Encode(prefs), f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
