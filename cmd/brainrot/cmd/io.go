package cmd

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
)

// isTTY reports whether the given file is a terminal. We use it once at
// startup to pick the default --output mode. The signature takes any File
// to ease testing with bytes.Buffer (not a *os.File → returns false).
func isTTY(f *os.File) bool {
	if f == nil {
		return false
	}
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	return (fi.Mode() & os.ModeCharDevice) != 0
}

// emit writes the value in the user-selected output format. tableFn is
// invoked only when --output=table; it formats one or more lines into the
// tabwriter for compact human rendering. json mode just Encodes value.
//
// We intentionally don't try to be clever — there's no "auto select columns
// from JSON keys" because that is fragile and the agent-driving use case
// always wants json anyway.
func emit(value any, tableFn func(w *tabwriter.Writer)) error {
	switch flagOutput {
	case "json":
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(value)
	case "table":
		if tableFn == nil {
			// Some commands (e.g. raw GET) have no nice table form; fall
			// back to pretty JSON so the human still sees the result.
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			return enc.Encode(value)
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		tableFn(tw)
		return tw.Flush()
	default:
		return fmt.Errorf("unknown --output mode %q (want json|table)", flagOutput)
	}
}

// readContent resolves a message-body input from the three flags brainrot
// uses everywhere: --content, --content-stdin, --content-file. Exactly one
// must be set (Cobra-side guard); on Windows non-ASCII MUST come through
// --content-file because PowerShell ASCIIEncoding silently corrupts stdin.
func readContent(inline, file string, fromStdin bool) (string, error) {
	set := 0
	if inline != "" {
		set++
	}
	if file != "" {
		set++
	}
	if fromStdin {
		set++
	}
	if set != 1 {
		return "", fmt.Errorf("exactly one of --content / --content-file / --content-stdin must be set")
	}
	switch {
	case inline != "":
		// Cobra delivers `\n` literal; expand the documented escapes so a
		// one-line invocation can still get newlines / tabs in the body.
		return expandEscapes(inline), nil
	case file != "":
		b, err := os.ReadFile(file)
		if err != nil {
			return "", err
		}
		return string(b), nil
	case fromStdin:
		b, err := io.ReadAll(os.Stdin)
		if err != nil {
			return "", err
		}
		return string(b), nil
	}
	return "", nil
}

func expandEscapes(s string) string {
	// Same set the multica CLI supports. Intentionally minimal — anything
	// fancier should use --content-file.
	r := strings.NewReplacer(`\n`, "\n", `\r`, "\r", `\t`, "\t", `\\`, `\`)
	return r.Replace(s)
}
