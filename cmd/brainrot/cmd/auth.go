package cmd

import (
	"bufio"
	"errors"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"
)

var authCmd = &cobra.Command{
	Use:   "auth",
	Short: "Authenticate and manage Personal Access Tokens.",
}

// brainrot auth login — interactive bootstrap.
//
// The flow:
//   1. Prompt for email + password.
//   2. POST /api/v1/auth/login to obtain a session cookie (in a cookiejar).
//   3. POST /api/v1/auth/tokens authenticated with that session, ask for a
//      PAT named "auto-login <hostname> <date>".
//   4. Write the new PAT to ~/.brainrot/cli.json.
//   5. POST /api/v1/auth/logout to invalidate the now-unneeded session.

var (
	loginEmail   string
	loginServer  string
	loginTokName string
)

var authLoginCmd = &cobra.Command{
	Use:   "login",
	Short: "Log in once, mint a PAT, store it in ~/.brainrot/cli.json.",
	Long: `Authenticates against the brainrot server using email + password, then
exchanges that session for a long-lived Personal Access Token saved in
~/.brainrot/cli.json. Future CLI invocations don't need to log in again.

Brainrot has no third-party OAuth — credentials are typed directly into the
terminal. The password is read without echo. The session is destroyed
immediately after the PAT is minted; only the PAT persists on disk.`,
	RunE: runAuthLogin,
}

func init() {
	authLoginCmd.Flags().StringVar(&loginEmail, "email", "", "email to log in as (interactive prompt if absent)")
	authLoginCmd.Flags().StringVar(&loginServer, "server", "", "server URL (defaults to BRAINROT_SERVER_URL or http://localhost:8080)")
	authLoginCmd.Flags().StringVar(&loginTokName, "name", "", "PAT name (defaults to auto-login@hostname)")
	authCmd.AddCommand(authLoginCmd)
	rootCmd.AddCommand(authCmd)
}

func runAuthLogin(cmd *cobra.Command, args []string) error {
	server := loginServer
	if server == "" {
		server = firstNonEmpty(os.Getenv("BRAINROT_SERVER_URL"), "http://localhost:8080")
	}
	server = strings.TrimRight(server, "/")

	in := bufio.NewReader(os.Stdin)
	if loginEmail == "" {
		fmt.Fprint(os.Stderr, "Email: ")
		s, err := in.ReadString('\n')
		if err != nil {
			return err
		}
		loginEmail = strings.TrimSpace(s)
	}
	if loginEmail == "" {
		return errors.New("email is required")
	}

	fmt.Fprint(os.Stderr, "Password: ")
	pwBytes, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Fprintln(os.Stderr) // newline after the no-echo prompt
	if err != nil {
		return fmt.Errorf("read password: %w", err)
	}
	password := string(pwBytes)
	if password == "" {
		return errors.New("password is required")
	}

	jar, _ := cookiejar.New(nil)
	hc := &http.Client{Jar: jar, Timeout: 30 * time.Second}

	// 1. Login → session cookie lands in the jar.
	if err := postJSON(hc, server+"/api/v1/auth/login", map[string]string{
		"email":    loginEmail,
		"password": password,
	}, nil); err != nil {
		return fmt.Errorf("login: %w", err)
	}

	// 2. Mint PAT using that session.
	if loginTokName == "" {
		host, _ := os.Hostname()
		loginTokName = "cli@" + host + " " + time.Now().UTC().Format("2006-01-02")
	}
	var result struct {
		ID     string `json:"id"`
		Name   string `json:"name"`
		Prefix string `json:"prefix"`
		Token  string `json:"token"`
	}
	if err := postJSON(hc, server+"/api/v1/auth/tokens", map[string]string{
		"name": loginTokName,
	}, &result); err != nil {
		return fmt.Errorf("create token: %w", err)
	}
	if result.Token == "" {
		return errors.New("server did not return a token; refusing to write empty PAT")
	}

	// 3. Save the PAT into cli.json. Server URL goes in too so future
	//    invocations don't need --server.
	cfg, _ := loadConfig()
	cfg.Server = server
	cfg.Token = result.Token
	if err := saveConfig(cfg); err != nil {
		return fmt.Errorf("save config: %w", err)
	}

	// 4. Best-effort logout (the session is no longer useful — we'll
	//    use the PAT from here on). Failure is non-fatal.
	_ = postJSON(hc, server+"/api/v1/auth/logout", nil, nil)

	fmt.Fprintf(os.Stderr, "Logged in. PAT %q (prefix %s) saved.\n", result.Name, result.Prefix)
	return nil
}

// brainrot auth tokens — list / create / revoke.

var authTokensCmd = &cobra.Command{
	Use:   "tokens",
	Short: "Manage Personal Access Tokens.",
}

type patSummary struct {
	ID         string  `json:"id"`
	Name       string  `json:"name"`
	Prefix     string  `json:"prefix"`
	ExpiresAt  *string `json:"expires_at"`
	RevokedAt  *string `json:"revoked_at"`
	LastUsedAt *string `json:"last_used_at"`
	CreatedAt  string  `json:"created_at"`
}

var authTokensListCmd = &cobra.Command{
	Use:   "list",
	Short: "List my PATs.",
	RunE: func(cmd *cobra.Command, args []string) error {
		var rows []patSummary
		if err := rt.cli.get("/api/v1/auth/tokens", &rows); err != nil {
			return err
		}
		return emit(rows, func(w *tabwriter.Writer) {
			fmt.Fprintln(w, "ID\tNAME\tPREFIX\tEXPIRES\tREVOKED\tLAST_USED\tCREATED")
			for _, r := range rows {
				fmt.Fprintf(w, "%s\t%s\tbrp_%s\t%s\t%s\t%s\t%s\n",
					r.ID, r.Name, r.Prefix,
					optStr(r.ExpiresAt), optStr(r.RevokedAt), optStr(r.LastUsedAt),
					r.CreatedAt)
			}
		})
	},
}

var (
	createTokName    string
	createTokExpires string
)

var authTokensCreateCmd = &cobra.Command{
	Use:   "create",
	Short: "Mint a new PAT (returns the plaintext token exactly once).",
	RunE: func(cmd *cobra.Command, args []string) error {
		if createTokName == "" {
			return errors.New("--name is required")
		}
		body := map[string]string{"name": createTokName}
		if createTokExpires != "" {
			t, err := time.ParseDuration(createTokExpires)
			if err == nil {
				body["expires_at"] = time.Now().Add(t).UTC().Format(time.RFC3339)
			} else {
				// Allow RFC3339 absolute too.
				if _, err := time.Parse(time.RFC3339, createTokExpires); err == nil {
					body["expires_at"] = createTokExpires
				} else {
					return fmt.Errorf("--expires must be duration (e.g. 720h) or RFC3339 timestamp")
				}
			}
		}
		var out struct {
			ID     string `json:"id"`
			Name   string `json:"name"`
			Prefix string `json:"prefix"`
			Token  string `json:"token"`
		}
		if err := rt.cli.post("/api/v1/auth/tokens", body, &out); err != nil {
			return err
		}
		return emit(out, func(w *tabwriter.Writer) {
			fmt.Fprintln(w, "FIELD\tVALUE")
			fmt.Fprintf(w, "ID\t%s\n", out.ID)
			fmt.Fprintf(w, "Name\t%s\n", out.Name)
			fmt.Fprintf(w, "Token\t%s\n", out.Token)
			fmt.Fprintf(w, "WARNING\tThis token will never be shown again.\n")
		})
	},
}

var authTokensRevokeCmd = &cobra.Command{
	Use:   "revoke <token-id>",
	Short: "Revoke a PAT by id.",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		return rt.cli.del("/api/v1/auth/tokens/" + args[0])
	},
}

func init() {
	authTokensCreateCmd.Flags().StringVar(&createTokName, "name", "", "human label for this token")
	authTokensCreateCmd.Flags().StringVar(&createTokExpires, "expires", "", "duration (e.g. 720h) or RFC3339 expiry; empty = never")
	authTokensCmd.AddCommand(authTokensListCmd, authTokensCreateCmd, authTokensRevokeCmd)
	authCmd.AddCommand(authTokensCmd)
}

func optStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
