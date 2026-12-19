package daytona

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadAPIKeyFromEnvFile(t *testing.T) {
	cases := []struct {
		name    string
		content string
		want    string
	}{
		{
			name:    "plain key=val ignores internal key and comments",
			content: "# DAYTONA_API_KEY=commented\nDAYTONA_INTERNAL_API_KEY=wrong\nDAYTONA_API_KEY=plain_val\n",
			want:    "plain_val",
		},
		{
			name:    "double quoted",
			content: `DAYTONA_API_KEY="quoted_val"` + "\n",
			want:    "quoted_val",
		},
		{
			name:    "single quoted with export",
			content: "export DAYTONA_API_KEY='single_val'\n",
			want:    "single_val",
		},
		{
			name:    "missing key",
			content: "OTHER=123\n",
			want:    "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "env.conf")
			if err := os.WriteFile(p, []byte(tc.content), 0600); err != nil {
				t.Fatal(err)
			}
			if got := loadAPIKeyFromEnvFile(p); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}

	if got := loadAPIKeyFromEnvFile(filepath.Join(t.TempDir(), "missing.conf")); got != "" {
		t.Fatalf("missing file: got %q, want empty", got)
	}
}
