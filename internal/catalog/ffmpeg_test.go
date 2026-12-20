package catalog

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	dt "github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

func TestPosterInstallers(t *testing.T) {
	for _, tc := range []struct {
		platform, name, program string
		args                    []string
	}{
		{"darwin", "Homebrew", "brew", []string{"install", "ffmpeg"}},
		{"windows", "WinGet", "winget", []string{"install", "--exact", "--id", "Gyan.FFmpeg", "--source", "winget", "--disable-interactivity"}},
		{"linux", "apt-get", "pkexec", []string{"/tools/apt-get", "install", "-y", "ffmpeg"}},
	} {
		p := availableInstaller(tc.platform, func(name string) (string, error) { return "/tools/" + name, nil })
		if p.Name != tc.name || p.program != "/tools/"+tc.program || !slices.Equal(p.args, tc.args) {
			t.Errorf("unexpected installer %+v", p)
		}
		missing := availableInstaller(tc.platform, func(string) (string, error) { return "", exec.ErrNotFound })
		if missing.install(t.Context()) == nil {
			t.Fatal("missing installer accepted")
		}
	}
}

func TestPreviewActions(t *testing.T) {
	a := openTest(t, newFake())
	const host = "127.0.0.1:8787"
	post := func(path, body string) int {
		return request(a.Handler(host), "POST", "/api/previews/"+path, host, "http://"+host, "", body).Code
	}
	if post("backfill", "{}") != http.StatusBadRequest || post("backfill", `{"confirm":true}`) != http.StatusConflict || post("install", `{"installer":"Homebrew"}`) != http.StatusConflict {
		t.Fatal("allowed unconfirmed or legacy action")
	}
	if runtime.GOOS != "linux" {
		return
	}
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	a.opts.CatalogVersion = 2
	for _, name := range []string{"apt-get", "pkexec"} {
		body := `#!/bin/sh
[ "$1" = "$PATH/apt-get" ] && [ "$2 $3 $4" = "install -y ffmpeg" ] || exit 1
echo '#!/bin/sh
[ "$1" = "-version" ] && echo ok > "$PATH/checked"' > "$PATH/ffmpeg"
/bin/chmod +x "$PATH/ffmpeg"
`
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if post("install", `{"installer":"other"}`) != 409 || post("install", `{"installer":"apt-get"}`) != 202 {
		t.Fatal("installer confirmation mismatch")
	}
	waitJob(t, a)
	if data, err := os.ReadFile(filepath.Join(dir, "checked")); err != nil || string(data) != "ok\n" || a.jobState().Error != "" {
		t.Fatalf("verification missing %v %+v", err, a.jobState())
	}
	if post("install", `{"installer":"apt-get"}`) != 409 {
		t.Fatal("reinstalled existing tool")
	}
	if err := os.WriteFile(filepath.Join(dir, "ffmpeg"), []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	p := posterInstaller{Name: "fixture", program: "/bin/true"}
	if err := p.install(t.Context()); err == nil {
		t.Fatal("failed FFmpeg version check accepted")
	}
	p.program = "/bin/false"
	if err := p.install(t.Context()); err == nil {
		t.Fatal("failed install accepted")
	}
}

func TestVideoPosterFallback(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("isolated POSIX PATH fixture")
	}
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	f, err := os.CreateTemp(dir, "video")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	row := record{}
	cloud := &AWSCloud{}
	if err = cloud.generatePreviews(t.Context(), row, Asset{Name: "clip.mp4", Size: 500}, nil, nil, defaultPreviews()); !errors.Is(err, errPosterTool) {
		t.Fatal(err)
	}
	for _, width := range []string{"320", "1280"} {
		m := row["thumbnails"].(*dt.AttributeValueMemberM).Value[width].(*dt.AttributeValueMemberM).Value
		if attrText(m, "code") != "poster_tool_missing" || !m["retryable"].(*dt.AttributeValueMemberBOOL).Value {
			t.Fatal(m)
		}
	}
	var buf bytes.Buffer
	if err = png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 24, 16))); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "frame"), buf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
case "$*" in
 *"-ss 1 "*) echo tried > "$PATH/tried"; exit 0;;
 *"-ss 0 "*) [ -f "$PATH/tried" ] && /bin/cat "$PATH/frame";;
esac`
	if err = os.WriteFile(filepath.Join(dir, "ffmpeg"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	img, err := videoPoster(t.Context(), f)
	if err != nil || img.Bounds() != image.Rect(0, 0, 24, 16) {
		t.Fatalf("fallback failed %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err = videoPoster(ctx, f); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
