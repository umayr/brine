package backup

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/legacybroker"
	"github.com/umayr/brine/internal/localattempts"
	"github.com/umayr/brine/internal/secretbindings"
	"github.com/umayr/brine/internal/snapshothistory"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/targetregistry"
	"github.com/umayr/brine/internal/webhooks"
)

// Inventory lists what Brine's loaders report, by section. It holds names and
// identifiers only.
type Inventory map[string][]string

// Keys are the externally provisioned key files the loaders need.
type Keys struct{ Webhooks, SourceHistory string }

// Load opens a restored copy (target/<role>) with Brine's own loaders. It starts
// no server, worker, engine or remote connection. Loaders may run their normal
// startup recovery, so never point it at live state.
func Load(ctx context.Context, manifest Manifest, target string, keys Keys) (Inventory, error) {
	target, err := filepath.EvalSymlinks(target)
	if err != nil {
		return nil, errors.New("restored copy is unavailable")
	}
	inventory := Inventory{}
	var failed []error
	for _, source := range manifest.Sources {
		root := filepath.Join(target, source.Role)
		var err error
		switch source.Role {
		case "data":
			err = loadData(inventory, root)
		case "registry":
			err = loadRegistry(inventory, root)
		case "webhooks":
			err = loadWebhooks(ctx, inventory, root, keys.Webhooks)
		case "source-history":
			// The archive is bound to its original path, not to this copy.
			err = loadSourceHistory(ctx, inventory, root, source.Path, keys.SourceHistory, filepath.Join(target, "data"))
		case "local-attempts":
			var attempts *localattempts.Store
			if attempts, err = localattempts.Open(root); err == nil {
				err = attempts.Close()
			}
		}
		// Loader errors can quote file contents, so only the section is reported.
		if err != nil {
			failed = append(failed, fmt.Errorf("the restored %s state could not be loaded", source.Role))
		}
	}
	return inventory, errors.Join(failed...)
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return !errors.Is(err, fs.ErrNotExist)
}

func loadData(inventory Inventory, data string) error {
	st, err := store.NewFSStore(data)
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(filepath.Join(data, "stacks"))
	if err != nil {
		return err
	}
	inventory["stacks"] = []string{}
	for _, entry := range entries {
		if !entry.IsDir() || store.ValidateStackName(entry.Name()) != nil {
			continue
		}
		stack, err := st.Get(entry.Name())
		if err != nil {
			// Kept visible: a fenced or damaged stack is restored as it was.
			inventory["unreadable stacks"] = append(inventory["unreadable stacks"], entry.Name())
			continue
		}
		source := "workspace"
		if stack.Git != nil {
			source = "git"
		}
		if _, err := st.ReadPkl(stack.Name); err != nil {
			source += ", entrypoint unreadable"
		}
		inventory["stacks"] = append(inventory["stacks"], stack.Name+" ("+source+")")
		if stack.SourceHistory != nil && len(stack.SourceHistory.Revisions) > 0 {
			inventory["source history revisions"] = append(inventory["source history revisions"], stack.Name+"="+strconv.Itoa(len(stack.SourceHistory.Revisions)))
		}
	}
	if exists(filepath.Join(data, "recipes")) {
		recipes, err := store.NewFSRecipeStore(data)
		if err != nil {
			return err
		}
		list, err := recipes.List()
		if err != nil {
			return err
		}
		for _, recipe := range list {
			inventory["recipes"] = append(inventory["recipes"], recipe.Slug)
		}
		slices.Sort(inventory["recipes"])
	}
	members, err := auth.AccountInventory(data)
	if err != nil {
		return err
	}
	inventory["accounts"] = members
	if exists(filepath.Join(data, "quarantine.json")) {
		if _, err := secretbindings.OpenQuarantine(data); err != nil {
			return err
		}
	}
	if exists(filepath.Join(data, "manual-deployments.json")) {
		intents, err := st.ExistingManualIntents()
		if err != nil {
			return err
		}
		inventory["deployment records"] = []string{strconv.Itoa(len(intents))}
	}
	if exists(filepath.Join(data, "host-deploys")) {
		summary, err := hostdeploy.NewStore(filepath.Join(data, "host-deploys")).Summary()
		if err != nil {
			return err
		}
		for stack, n := range summary {
			inventory["host deploy requests"] = append(inventory["host deploy requests"], fmt.Sprintf("%s=%d (%d unresolved)", stack, n[0], n[1]))
		}
		slices.Sort(inventory["host deploy requests"])
	}
	if agent := localAgentInventory(data); agent != nil {
		inventory["Brine's own agent"] = agent
	}
	broker, err := legacybroker.OpenState(data, nil)
	if err != nil {
		return err
	}
	if broker != nil {
		inventory["retired secret broker"] = []string{"opened"}
		broker.Close()
	}
	return nil
}

// localAgentInventory says whether Brine's own agent's state folder and identity
// key are in the backup, or nil when Brine never started the agent. The state
// holds Dill's journal, which a restore rolls back, and the key must live on one
// machine only.
func localAgentInventory(data string) []string {
	dir := filepath.Join(data, "local-agent")
	if !exists(dir) {
		return nil
	}
	line := func(name, path string) string {
		if exists(path) {
			return name + " present"
		}
		return name + " missing"
	}
	return []string{
		line("state folder", filepath.Join(dir, "state")),
		line("identity key", filepath.Join(dir, "state", "identity.key")),
	}
}

func loadRegistry(inventory Inventory, root string) error {
	registry, err := targetregistry.OpenExisting(root)
	if err != nil {
		return err
	}
	records, err := registry.List()
	if err != nil {
		return err
	}
	inventory["targets"] = []string{}
	for _, record := range records {
		inventory["targets"] = append(inventory["targets"], record.ID)
	}
	slices.Sort(inventory["targets"])
	return nil
}

func loadWebhooks(ctx context.Context, inventory Inventory, root, keyFile string) error {
	key, err := webhooks.LoadKey(keyFile)
	if err != nil {
		return err
	}
	defer clear(key)
	service, err := webhooks.OpenExisting(webhooks.Config{Directory: root, EncryptionKey: key})
	if err != nil {
		return err
	}
	defer service.Close()
	endpoints, err := service.Endpoints(ctx)
	if err != nil {
		return err
	}
	triggers, err := service.Triggers(ctx)
	if err != nil {
		return err
	}
	inventory["webhook endpoints"], inventory["webhook triggers"] = []string{}, []string{}
	for _, endpoint := range endpoints {
		inventory["webhook endpoints"] = append(inventory["webhook endpoints"], endpoint.ID)
	}
	for _, trigger := range triggers {
		inventory["webhook triggers"] = append(inventory["webhook triggers"], trigger.ID)
	}
	slices.Sort(inventory["webhook endpoints"])
	slices.Sort(inventory["webhook triggers"])
	return nil
}

func loadSourceHistory(ctx context.Context, inventory Inventory, root, original, key, data string) error {
	limits := snapshothistory.SourceArchiveLimits{Objects: snapshothistory.MaxSourceArchiveObjects, Bytes: snapshothistory.MaxSourceArchiveBytes}
	archive, err := snapshothistory.OpenSourceArchiveCopy(root, original, key, data, limits)
	if err != nil {
		return err
	}
	defer archive.Close()
	usage, err := archive.Usage(ctx)
	if err != nil {
		return err
	}
	inventory["source history objects"] = []string{strconv.Itoa(usage.Objects)}
	return nil
}
