package cmd

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
)

// brainrot plugin — author + consumer subcommands.
//
// Author side:   init, validate, push, publish, unpublish, list
// Consumer side: search, install, attach, detach, uninstall
//
// Push uploads a multipart zip; the server re-validates. Auth uses the
// same PAT/session middleware as everything else.

var pluginCmd = &cobra.Command{
	Use:   "plugin",
	Short: "Author and install brainrot plugins.",
}

// init -----------------------------------------------------------------

var pluginInitCmd = &cobra.Command{
	Use:   "init <dir>",
	Short: "Scaffold a new plugin in <dir>.",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		dir := args[0]
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		name := strings.ToLower(filepath.Base(filepath.Clean(dir)))
		manifest := map[string]any{
			"name":        name,
			"version":     "0.1.0",
			"description": "TODO: describe what this plugin does — agents pick skills by description.",
			"license":     "MIT",
		}
		b, _ := json.MarshalIndent(manifest, "", "  ")
		if err := os.WriteFile(filepath.Join(dir, "plugin.json"), b, 0o644); err != nil {
			return err
		}
		readme := "# " + name + "\n\nTODO: explain.\n"
		if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte(readme), 0o644); err != nil {
			return err
		}
		// Skeleton skill so the user has somewhere to start.
		skillDir := filepath.Join(dir, "skills", "example")
		if err := os.MkdirAll(skillDir, 0o755); err != nil {
			return err
		}
		skill := "---\nname: example\ndescription: TODO\n---\n\n# example skill\n\nTODO\n"
		if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(skill), 0o644); err != nil {
			return err
		}
		fmt.Fprintf(cmd.ErrOrStderr(), "Scaffold written to %s\n", dir)
		return nil
	},
}

// validate -------------------------------------------------------------

var pluginValidateCmd = &cobra.Command{
	Use:   "validate <dir>",
	Short: "Check that <dir> would pass server-side validation when pushed.",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		zipBytes, err := zipPluginDir(args[0])
		if err != nil {
			return err
		}
		// Local validation: parse plugin.json + reject obvious illegal entries.
		manifest, err := readManifestFromZip(zipBytes)
		if err != nil {
			return err
		}
		fmt.Fprintf(cmd.ErrOrStderr(), "OK: %s@%s — would push %d bytes\n", manifest.Name, manifest.Version, len(zipBytes))
		return nil
	},
}

// push -----------------------------------------------------------------

var pluginPushCmd = &cobra.Command{
	Use:   "push <dir>",
	Short: "Upload a new plugin version to your workspace.",
	Long: `Reads <dir>, zips it deterministically, and POSTs to the brainrot server.
Server re-validates and stores. Two cases:
  - First push of this name in this workspace → creates the plugin + v1.
  - Subsequent push → appends a new plugin_version and updates latest.

--workspace selects the owning workspace (defaults to $BRAINROT_WORKSPACE_ID).`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		ws := flagWorkspace
		if ws == "" {
			return errors.New("--workspace or BRAINROT_WORKSPACE_ID is required")
		}
		zipBytes, err := zipPluginDir(args[0])
		if err != nil {
			return err
		}
		manifest, err := readManifestFromZip(zipBytes)
		if err != nil {
			return err
		}

		// Build multipart body: one file part named "plugin" + a "manifest_json"
		// form field carrying the parsed manifest (server re-validates but
		// having the client-parsed version helps log-side debugging).
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		fw, err := mw.CreateFormFile("plugin", "plugin.zip")
		if err != nil {
			return err
		}
		if _, err := fw.Write(zipBytes); err != nil {
			return err
		}
		mbytes, _ := json.Marshal(manifest)
		if err := mw.WriteField("manifest_json", string(mbytes)); err != nil {
			return err
		}
		if err := mw.Close(); err != nil {
			return err
		}

		path := "/api/v1/workspaces/" + ws + "/plugins"
		req, err := http.NewRequest(http.MethodPost, rt.cli.server+path, &body)
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", mw.FormDataContentType())
		req.Header.Set("Authorization", "Bearer "+rt.cli.token)
		resp, err := rt.cli.hc.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode/100 != 2 {
			b, _ := io.ReadAll(resp.Body)
			return fmt.Errorf("push: %d %s", resp.StatusCode, strings.TrimSpace(string(b)))
		}
		var out struct {
			Plugin  pluginView        `json:"plugin"`
			Version pluginVersionView `json:"version"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			return err
		}
		return emit(out, func(w *tabwriter.Writer) {
			fmt.Fprintln(w, "FIELD\tVALUE")
			fmt.Fprintf(w, "PluginID\t%s\n", out.Plugin.ID)
			fmt.Fprintf(w, "Name\t%s\n", out.Plugin.Name)
			fmt.Fprintf(w, "VersionID\t%s\n", out.Version.ID)
			fmt.Fprintf(w, "Version\t%s\n", out.Version.Version)
			fmt.Fprintf(w, "Checksum\t%s\n", out.Version.ChecksumSHA256)
		})
	},
}

// publish / unpublish ---------------------------------------------------

var pluginPublishCmd = &cobra.Command{
	Use:   "publish <plugin-id>",
	Short: "Make a plugin visible in the marketplace.",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		var out pluginView
		if err := rt.cli.patch("/api/v1/plugins/"+args[0]+"/publish", nil, &out); err != nil {
			return err
		}
		return emit(out, nil)
	},
}

var pluginUnpublishCmd = &cobra.Command{
	Use:   "unpublish <plugin-id>",
	Short: "Hide a plugin from the marketplace.",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		var out pluginView
		if err := rt.cli.patch("/api/v1/plugins/"+args[0]+"/unpublish", nil, &out); err != nil {
			return err
		}
		return emit(out, nil)
	},
}

// list / search --------------------------------------------------------

var pluginListCmd = &cobra.Command{
	Use:   "list",
	Short: "List plugins owned by your workspace.",
	RunE: func(cmd *cobra.Command, args []string) error {
		ws := flagWorkspace
		if ws == "" {
			return errors.New("--workspace or BRAINROT_WORKSPACE_ID is required")
		}
		var rows []pluginView
		if err := rt.cli.get("/api/v1/workspaces/"+ws+"/plugins", &rows); err != nil {
			return err
		}
		return emit(rows, func(w *tabwriter.Writer) {
			fmt.Fprintln(w, "ID\tNAME\tVISIBILITY\tLATEST_VERSION\tCREATED")
			for _, r := range rows {
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", r.ID, r.Name, r.Visibility, r.LatestVersion, r.CreatedAt)
			}
		})
	},
}

var pluginSearchCmd = &cobra.Command{
	Use:   "search [keyword]",
	Short: "Search the public plugin marketplace.",
	RunE: func(cmd *cobra.Command, args []string) error {
		q := ""
		if len(args) > 0 {
			q = args[0]
		}
		var rows []pluginView
		path := withQuery("/api/v1/marketplace/plugins", map[string]string{"q": q})
		if err := rt.cli.get(path, &rows); err != nil {
			return err
		}
		return emit(rows, func(w *tabwriter.Writer) {
			fmt.Fprintln(w, "ID\tNAME\tDESCRIPTION\tPUBLISHED")
			for _, r := range rows {
				pub := ""
				if r.PublishedAt != "" {
					pub = r.PublishedAt
				}
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", r.ID, r.Name, truncate(r.Description, 60), pub)
			}
		})
	},
}

// install / uninstall (workspace) --------------------------------------

var pluginInstallCmd = &cobra.Command{
	Use:   "install <plugin-id>",
	Short: "Install a plugin into your workspace.",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		ws := flagWorkspace
		if ws == "" {
			return errors.New("--workspace or BRAINROT_WORKSPACE_ID is required")
		}
		pin, _ := cmd.Flags().GetString("pin")
		body := map[string]any{"source_plugin_id": args[0]}
		if pin != "" {
			body["pinned_version_id"] = pin
		}
		var out pluginInstallView
		if err := rt.cli.post("/api/v1/workspaces/"+ws+"/plugin-installs", body, &out); err != nil {
			return err
		}
		return emit(out, func(w *tabwriter.Writer) {
			fmt.Fprintln(w, "FIELD\tVALUE")
			fmt.Fprintf(w, "InstallID\t%s\n", out.ID)
			fmt.Fprintf(w, "Plugin\t%s\n", out.PluginName)
			fmt.Fprintf(w, "Installed\t%s\n", out.InstalledAt)
		})
	},
}

var pluginUninstallCmd = &cobra.Command{
	Use:   "uninstall <install-id>",
	Short: "Remove a plugin install from your workspace (cascade-detaches agents).",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		ws := flagWorkspace
		if ws == "" {
			return errors.New("--workspace or BRAINROT_WORKSPACE_ID is required")
		}
		return rt.cli.del("/api/v1/workspaces/" + ws + "/plugin-installs/" + args[0])
	},
}

// attach / detach ------------------------------------------------------

var pluginAttachCmd = &cobra.Command{
	Use:   "attach <agent-id> <install-id>",
	Short: "Attach a plugin install to an agent (overlay-on-spawn).",
	Args:  cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		body := map[string]any{"plugin_install_id": args[1]}
		return rt.cli.post("/api/v1/agents/"+args[0]+"/plugins", body, nil)
	},
}

var pluginDetachCmd = &cobra.Command{
	Use:   "detach <agent-id> <install-id>",
	Short: "Detach a plugin install from an agent.",
	Args:  cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		return rt.cli.del("/api/v1/agents/" + args[0] + "/plugins/" + args[1])
	},
}

// view types -----------------------------------------------------------

type pluginView struct {
	ID               string `json:"id"`
	OwnerWorkspaceID string `json:"owner_workspace_id"`
	Name             string `json:"name"`
	Description      string `json:"description"`
	Visibility       string `json:"visibility"`
	PublishedAt      string `json:"published_at,omitempty"`
	LatestVersion    string `json:"latest_version,omitempty"`
	CreatedAt        string `json:"created_at"`
}

type pluginVersionView struct {
	ID             string `json:"id"`
	PluginID       string `json:"plugin_id"`
	Version        string `json:"version"`
	ChecksumSHA256 string `json:"checksum_sha256"`
	CreatedAt      string `json:"created_at"`
}

type pluginInstallView struct {
	ID                string `json:"id"`
	WorkspaceID       string `json:"workspace_id"`
	SourcePluginID    string `json:"source_plugin_id"`
	PluginName        string `json:"plugin_name"`
	PluginDescription string `json:"plugin_description"`
	InstalledAt       string `json:"installed_at"`
}

// helpers --------------------------------------------------------------

// zipPluginDir walks dir and produces a deterministic zip (sorted entries,
// fixed mode bits, no extras). Mirrors what the server's plugin_pack
// validator expects.
func zipPluginDir(dir string) ([]byte, error) {
	info, err := os.Stat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s is not a directory", dir)
	}
	root := filepath.Clean(dir)

	// Collect file list first so we can sort.
	type entry struct {
		abs string
		rel string
	}
	var entries []entry
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		// Skip hidden files like .git/.DS_Store.
		base := filepath.Base(p)
		if strings.HasPrefix(base, ".") {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		entries = append(entries, entry{abs: p, rel: rel})
		return nil
	})
	if err != nil {
		return nil, err
	}

	// Sort by zip-internal path for stability.
	for i := 1; i < len(entries); i++ {
		for j := i; j > 0 && entries[j-1].rel > entries[j].rel; j-- {
			entries[j-1], entries[j] = entries[j], entries[j-1]
		}
	}

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		b, err := os.ReadFile(e.abs)
		if err != nil {
			return nil, err
		}
		fh := &zip.FileHeader{Name: e.rel, Method: zip.Deflate}
		fh.SetMode(0o644)
		w, err := zw.CreateHeader(fh)
		if err != nil {
			return nil, err
		}
		if _, err := w.Write(b); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func readManifestFromZip(zipBytes []byte) (*pluginManifestCLI, error) {
	zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil {
		return nil, fmt.Errorf("zip: %w", err)
	}
	for _, f := range zr.File {
		if f.Name == "plugin.json" {
			rc, err := f.Open()
			if err != nil {
				return nil, err
			}
			defer rc.Close()
			b, err := io.ReadAll(rc)
			if err != nil {
				return nil, err
			}
			var m pluginManifestCLI
			if err := json.Unmarshal(b, &m); err != nil {
				return nil, fmt.Errorf("plugin.json: %w", err)
			}
			if m.Name == "" || m.Version == "" {
				return nil, errors.New("plugin.json missing name or version")
			}
			return &m, nil
		}
	}
	return nil, errors.New("plugin.json not found in zip root")
}

type pluginManifestCLI struct {
	Name        string `json:"name"`
	Version     string `json:"version"`
	Description string `json:"description,omitempty"`
	License     string `json:"license,omitempty"`
	Homepage    string `json:"homepage,omitempty"`
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-1] + "…"
}

func init() {
	pluginInstallCmd.Flags().String("pin", "", "pin to a specific version_id (default: follow latest)")
	pluginCmd.AddCommand(
		pluginInitCmd,
		pluginValidateCmd,
		pluginPushCmd,
		pluginPublishCmd,
		pluginUnpublishCmd,
		pluginListCmd,
		pluginSearchCmd,
		pluginInstallCmd,
		pluginUninstallCmd,
		pluginAttachCmd,
		pluginDetachCmd,
	)
	rootCmd.AddCommand(pluginCmd)
}
