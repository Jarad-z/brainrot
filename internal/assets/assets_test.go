package assets

import (
	"strings"
	"testing"
)

func TestJeffInstructionsEmbedded(t *testing.T) {
	got := JeffInstructions()
	if len(got) == 0 {
		t.Fatal("JeffInstructions() is empty; embed failed")
	}
	if !strings.Contains(got, "Jeff") {
		t.Errorf("JeffInstructions() missing 'Jeff' marker; got first 80 chars: %q", got[:min(80, len(got))])
	}
}
