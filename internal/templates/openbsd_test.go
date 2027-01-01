package templates

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudbase/garm-provider-common/cloudconfig"
	runnerErrors "github.com/cloudbase/garm-provider-common/errors"
	commonParams "github.com/cloudbase/garm-provider-common/params"
	"github.com/cloudbase/garm/params"
)

const openBSDTestToken = "instance.token.value-42"

func TestOpenBSDTemplateContent(t *testing.T) {
	data, err := GetTemplateContent(params.OpenBSD, params.GithubEndpointType)
	if err != nil {
		t.Fatalf("github openbsd template: %v", err)
	}
	if err := ValidateTemplate(data); err != nil {
		t.Fatalf("github openbsd template is invalid: %v", err)
	}
	var badRequest *runnerErrors.BadRequestError
	if _, err := GetTemplateContent(params.OpenBSD, params.GiteaEndpointType); !errors.As(err, &badRequest) {
		t.Fatalf("gitea openbsd: want a bad request, got %v", err)
	}
	// Each refusal is told apart from the missing-file error further down.
	_, err = GetTemplateContent(commonParams.OSType("plan9"), params.GithubEndpointType)
	if want := `could not find template for forge github and OS type: "plan9"`; err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("unknown OS: want %q, got %v", want, err)
	}
	_, err = GetTemplateContent(commonParams.Linux, params.EndpointType("gitlab"))
	if want := `could not find template for forge type: "gitlab"`; err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("unknown forge: want %q, got %v", want, err)
	}
}

// openBSDHost runs the rendered scripts under the local /bin/sh. The programs
// OpenBSD has and the test host lacks, or that need root, are replaced on PATH.
type openBSDHost struct {
	t        *testing.T
	root     string
	bin      string
	argvLog  string
	server   *httptest.Server
	mu       sync.Mutex
	requests []string
	bodies   []string
	files    map[string][]byte

	refuseIdle        bool
	startedBeforeIdle bool
}

func newOpenBSDHost(t *testing.T) *openBSDHost {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}
	for _, tool := range []string{"curl", "openssl", "git", "tar"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not installed", tool)
		}
	}
	root := t.TempDir()
	h := &openBSDHost{
		t:       t,
		root:    root,
		bin:     filepath.Join(root, "bin"),
		argvLog: filepath.Join(root, "argv.log"),
		files:   map[string][]byte{},
	}
	h.server = httptest.NewTLSServer(http.HandlerFunc(h.serve))
	t.Cleanup(h.server.Close)
	h.mkdir("bin")
	h.mkdir("home")
	h.mkdir("conf")
	h.write("ca.pem", string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: h.server.Certificate().Raw})), 0o600)

	curl, err := exec.LookPath("curl")
	if err != nil {
		t.Fatal(err)
	}
	h.stub("curl", `echo "curl $*" >> "`+h.argvLog+`"
exec "`+curl+`" "$@"`)
	h.stub("id", "exit 1")
	h.stub("useradd", `echo "useradd $*" >> "`+h.argvLog+`"
mkdir -p "$3"`)
	tar, err := exec.LookPath("tar")
	if err != nil {
		t.Fatal(err)
	}
	h.stub("tar", `echo "tar $*" >> "`+h.argvLog+`"
exec "`+tar+`" "$@"`)
	// The modes are read when the directory is handed to the runner account.
	h.stub("chown", `ls -l "$3/.jitconfig" "$3/start.sh" >> "`+filepath.Join(root, "modes.log")+`"`)
	h.stub("node", "exit 0")
	h.stub("sha256", `[ -f "$2" ] || exit 1
echo "$STUB_SHA256"`)
	h.stub("su", `echo "su $*" >> "`+h.argvLog+`"
exec /bin/sh -c "$6"`)
	return h
}

func (h *openBSDHost) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.requests = append(h.requests, r.Method+" "+r.URL.Path)
	h.bodies = append(h.bodies, string(body))
	if r.URL.Path != "/runner.tar.gz" && r.Header.Get("Authorization") != "Bearer "+openBSDTestToken {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if strings.Contains(string(body), `"status": "idle"`) {
		// A runner started before this report is answered has time to show.
		time.Sleep(500 * time.Millisecond)
		h.startedBeforeIdle = strings.Contains(h.read("argv.log"), "su -l")
		if h.refuseIdle {
			w.WriteHeader(http.StatusForbidden)
			return
		}
	}
	if r.Method == http.MethodPost {
		return
	}
	data, ok := h.files[r.URL.Path]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	_, _ = w.Write(data)
}

func (h *openBSDHost) mkdir(name string) {
	h.t.Helper()
	if err := os.MkdirAll(filepath.Join(h.root, name), 0o700); err != nil {
		h.t.Fatal(err)
	}
}

func (h *openBSDHost) write(name, content string, mode os.FileMode) {
	h.t.Helper()
	if err := os.WriteFile(filepath.Join(h.root, name), []byte(content), mode); err != nil {
		h.t.Fatal(err)
	}
}

func (h *openBSDHost) read(name string) string {
	h.t.Helper()
	data, err := os.ReadFile(filepath.Join(h.root, name))
	if err != nil && !os.IsNotExist(err) {
		h.t.Fatal(err)
	}
	return string(data)
}

func (h *openBSDHost) stub(name, body string) {
	h.write(filepath.Join("bin", name), "#!/bin/sh\n"+body+"\n", 0o700)
}

func (h *openBSDHost) run(script []byte, env ...string) (string, error) {
	h.write("script.sh", string(script), 0o600)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/sh", filepath.Join(h.root, "script.sh"))
	cmd.Env = append([]string{
		"PATH=" + h.bin + string(os.PathListSeparator) + os.Getenv("PATH"),
		"CURL_CA_BUNDLE=" + filepath.Join(h.root, "ca.pem"),
	}, env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (h *openBSDHost) seen() (string, string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return strings.Join(h.requests, "\n"), strings.Join(h.bodies, "\n")
}

// runnerArchive is a fake github-act-runner that records its JIT configuration.
func (h *openBSDHost) runnerArchive() []byte {
	h.t.Helper()
	h.mkdir("archive")
	h.write("archive/github-act-runner", "#!/bin/sh\necho \"$* $ACTIONS_RUNNER_INPUT_JITCONFIG\" > ran.tmp\nmv ran.tmp ran\n", 0o700)
	tarball := filepath.Join(h.root, "runner.tar.gz")
	if out, err := exec.Command("tar", "-czf", tarball, "-C", filepath.Join(h.root, "archive"), "github-act-runner").CombinedOutput(); err != nil {
		h.t.Fatalf("tar: %v: %s", err, out)
	}
	data, err := os.ReadFile(tarball)
	if err != nil {
		h.t.Fatal(err)
	}
	return data
}

func (h *openBSDHost) installScript(jit bool) []byte {
	h.t.Helper()
	tpl, err := GetTemplateContent(params.OpenBSD, params.GithubEndpointType)
	if err != nil {
		h.t.Fatal(err)
	}
	script, err := RenderRunnerInstallScript(string(tpl), InstallContext{
		InstallRunnerParams: cloudconfig.InstallRunnerParams{
			CallbackURL:    h.server.URL + "/callbacks",
			CallbackToken:  openBSDTestToken,
			MetadataURL:    h.server.URL + "/metadata",
			RunnerUsername: "runner",
			UseJITConfig:   jit,
		},
	})
	if err != nil {
		h.t.Fatal(err)
	}
	text := string(script)
	for from, to := range map[string]string{
		"CONF_DIR=/etc/garm-runner\n":         "CONF_DIR='" + filepath.Join(h.root, "conf") + "'\n",
		"HOME_BASE=/home\n":                   "HOME_BASE='" + filepath.Join(h.root, "home") + "'\n",
		"LOG_FILE=/var/log/garm-runner.log\n": "LOG_FILE='" + filepath.Join(h.root, "runner.log") + "'\n",
	} {
		if !strings.Contains(text, from) {
			h.t.Fatalf("the script has no %q line", from)
		}
		text = strings.Replace(text, from, to, 1)
	}
	return []byte(text)
}

func (h *openBSDHost) prepareInstall() (sum string) {
	h.t.Helper()
	archive := h.runnerArchive()
	digest := sha256.Sum256(archive)
	sum = hex.EncodeToString(digest[:])
	h.files["/runner.tar.gz"] = archive
	for _, name := range []string{"runner", "credentials", "credentials_rsaparams"} {
		h.files["/metadata/credentials/"+name] = []byte(`{"file":"` + name + ` secret"}`)
	}
	h.write("conf/url", h.server.URL+"/runner.tar.gz\n", 0o600)
	h.write("conf/sha256", sum+"\n", 0o600)
	return sum
}

func TestOpenBSDInstallScriptStartsTheRunner(t *testing.T) {
	h := newOpenBSDHost(t)
	sum := h.prepareInstall()

	out, err := h.run(h.installScript(true), "STUB_SHA256="+sum)
	if err != nil {
		t.Fatalf("install failed: %v\n%s", err, out)
	}

	ran := ""
	for deadline := time.Now().Add(20 * time.Second); ran == "" && time.Now().Before(deadline); {
		time.Sleep(20 * time.Millisecond)
		ran = h.read("home/runner/actions-runner/ran")
	}
	command, blob, ok := strings.Cut(strings.TrimSpace(ran), " ")
	if !ok || command != "run" {
		t.Fatalf("runner was not started with its JIT configuration: %q\n%s", ran, h.read("runner.log"))
	}
	decoded, err := base64.StdEncoding.DecodeString(blob)
	if err != nil {
		t.Fatalf("JIT blob is not base64: %v", err)
	}
	files := map[string]string{}
	if err := json.Unmarshal(decoded, &files); err != nil {
		t.Fatalf("JIT blob is not JSON: %v: %s", err, decoded)
	}
	for _, name := range []string{"runner", "credentials", "credentials_rsaparams"} {
		content, err := base64.StdEncoding.DecodeString(files["."+name])
		if err != nil || string(content) != `{"file":"`+name+` secret"}` {
			t.Fatalf("JIT file .%s: %q, %v", name, content, err)
		}
	}
	if _, err := os.Stat(filepath.Join(h.root, "home/runner/actions-runner/.jitconfig")); !os.IsNotExist(err) {
		t.Fatalf("the JIT configuration was left on disk: %v", err)
	}

	h.mu.Lock()
	early := h.startedBeforeIdle
	h.mu.Unlock()
	if early {
		t.Fatal("the runner was started before GARM accepted the idle report")
	}
	modes := strings.Split(strings.TrimSpace(h.read("modes.log")), "\n")
	if len(modes) != 2 || !strings.HasPrefix(modes[0], "-rw-------") || !strings.HasPrefix(modes[1], "-rw-------") {
		t.Fatalf("the JIT configuration and start.sh must be private: %q", modes)
	}
	for name, want := range map[string]os.FileMode{
		"home/runner/actions-runner":          0o700,
		"home/runner/actions-runner/start.sh": 0o600,
		"runner.log":                          0o600,
	} {
		info, err := os.Stat(filepath.Join(h.root, name))
		if err != nil || info.Mode().Perm() != want {
			t.Fatalf("%s: want mode %o, got %v %v", name, want, info, err)
		}
	}

	argv := h.read("argv.log")
	for _, secret := range []string{openBSDTestToken, blob, files[".credentials_rsaparams"]} {
		if strings.Contains(argv, secret) || strings.Contains(out, secret) || strings.Contains(h.read("runner.log"), secret) {
			t.Fatalf("a secret reached a command line or a log:\n%s\n%s", argv, out)
		}
	}
	if !strings.Contains(argv, "useradd -m -d ") {
		t.Fatalf("the runner account was not created: %s", argv)
	}
	if _, bodies := h.seen(); !strings.Contains(bodies, `"status": "idle"`) || !strings.Contains(bodies, `"os_name"`) {
		t.Fatalf("garm was not told the runner is idle: %s", bodies)
	}
}

func TestOpenBSDInstallScriptRefusals(t *testing.T) {
	for _, tc := range []struct {
		name    string
		prepare func(h *openBSDHost)
		jit     bool
		message string
	}{
		{"no JIT", func(*openBSDHost) {}, false, "require just-in-time registration"},
		{"no URL", func(h *openBSDHost) { h.write("conf/url", "", 0o600) }, true, "no runner download URL"},
		{"no sha256", func(h *openBSDHost) { h.write("conf/sha256", "", 0o600) }, true, "no runner sha256"},
		{"idle refused", func(h *openBSDHost) { h.refuseIdle = true }, true, "failed to report the runner idle"},
		{"wrong sha256", func(h *openBSDHost) { h.write("conf/sha256", strings.Repeat("0", 64), 0o600) }, true, "sha256 mismatch"},
		{"plain http", func(h *openBSDHost) { h.write("conf/url", "http://127.0.0.1:1/runner.tar.gz", 0o600) }, true, "must be https"},
		{"download fails", func(h *openBSDHost) { h.write("conf/url", h.server.URL+"/absent", 0o600) }, true, "failed to download the runner"},
		{"empty JIT file", func(h *openBSDHost) { h.files["/metadata/credentials/runner"] = nil }, true, "failed to download the JIT file runner"},
		{"missing JIT file", func(h *openBSDHost) { delete(h.files, "/metadata/credentials/runner") }, true, "failed to download the JIT file runner"},
		{"archive without runner", func(h *openBSDHost) { h.stub("tar", "exit 0") }, true, "no github-act-runner executable"},
		{"used directory", func(h *openBSDHost) { h.mkdir("home/runner/actions-runner") }, true, "already exists"},
		{"no home", func(h *openBSDHost) { h.stub("id", "exit 0") }, true, "no home directory"},
		{"useradd fails", func(h *openBSDHost) { h.stub("useradd", "exit 1") }, true, "failed to create the runner account"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newOpenBSDHost(t)
			sum := h.prepareInstall()
			tc.prepare(h)
			out, err := h.run(h.installScript(tc.jit), "STUB_SHA256="+sum)
			if err == nil || !strings.Contains(out, tc.message) {
				t.Fatalf("want a refusal mentioning %q, got %v\n%s", tc.message, err, out)
			}
			if _, bodies := h.seen(); !strings.Contains(bodies, `"status": "failed"`) {
				t.Fatalf("garm was not told about the failure: %s", bodies)
			}
			// Nothing is extracted unless the archive was downloaded and verified.
			if !slices.Contains([]string{"idle refused", "archive without runner", "empty JIT file", "missing JIT file"}, tc.name) {
				for _, line := range strings.Split(h.read("argv.log"), "\n") {
					if strings.HasPrefix(line, "tar ") {
						t.Fatalf("the archive was extracted despite the refusal: %s", line)
					}
				}
			}
			if h.read("home/runner/actions-runner/ran") != "" || strings.Contains(h.read("argv.log"), "su -l") {
				t.Fatal("the runner was started despite the refusal")
			}
		})
	}
}

func TestOpenBSDWrapper(t *testing.T) {
	for _, tc := range []struct {
		name    string
		script  string
		message string
	}{
		{"runs the install script", "echo ran > \"$MARKER\"\n", ""},
		{"install script fails", "exit 3\n", "install script failed"},
		{"install script is missing", "", "failed to fetch install script (HTTP 404)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newOpenBSDHost(t)
			if tc.script != "" {
				h.files["/metadata/install-script/"] = []byte(tc.script)
			}
			wrapper, err := RenderRunnerInstallWrapper(context.Background(), params.OpenBSD,
				h.server.URL+"/metadata", h.server.URL+"/callbacks", openBSDTestToken, commonParams.ProxyConfig{})
			if err != nil {
				t.Fatal(err)
			}
			marker := filepath.Join(h.root, "marker")
			out, err := h.run(wrapper, "MARKER="+marker)
			if strings.Contains(h.read("argv.log"), openBSDTestToken) || strings.Contains(out, openBSDTestToken) {
				t.Fatalf("the token reached a command line or the output: %s", out)
			}
			requests, _ := h.seen()
			if tc.message == "" {
				if err != nil || h.read("marker") != "ran\n" {
					t.Fatalf("install script did not run: %v\n%s", err, out)
				}
				return
			}
			if err == nil || !strings.Contains(out, tc.message) {
				t.Fatalf("want %q, got %v\n%s", tc.message, err, out)
			}
			if !strings.Contains(requests, "POST /callbacks/status") {
				t.Fatalf("garm was not told about the failure: %s", requests)
			}
		})
	}
}

func TestOpenBSDWrapperRefusesLineBreaks(t *testing.T) {
	const value = "localhost\nGARM_EOF\nreboot"
	var badRequest *runnerErrors.BadRequestError
	_, err := RenderRunnerInstallWrapper(context.Background(), params.OpenBSD,
		"https://garm/metadata", "https://garm/callbacks", "token", commonParams.ProxyConfig{NoProxy: value})
	if !errors.As(err, &badRequest) {
		t.Fatalf("want a refusal, got %v", err)
	}
	// Other operating systems keep their previous behaviour.
	if _, err := RenderRunnerInstallWrapper(context.Background(), commonParams.Linux,
		"https://garm/metadata", "https://garm/callbacks", "token", commonParams.ProxyConfig{NoProxy: value}); err != nil {
		t.Fatalf("linux: %v", err)
	}
}

func TestCheckOpenBSDInstallContext(t *testing.T) {
	valid := func() InstallContext {
		return InstallContext{InstallRunnerParams: cloudconfig.InstallRunnerParams{RunnerUsername: "runner"}}
	}
	if err := CheckOpenBSDInstallContext(valid()); err != nil {
		t.Fatalf("valid context: %v", err)
	}
	for name, change := range map[string]func(*InstallContext){
		"empty account":     func(c *InstallContext) { c.RunnerUsername = "" },
		"quote in account":  func(c *InstallContext) { c.RunnerUsername = "a'b" },
		"account too long":  func(c *InstallContext) { c.RunnerUsername = strings.Repeat("a", 32) },
		"account option":    func(c *InstallContext) { c.RunnerUsername = "-a" },
		"metadata URL":      func(c *InstallContext) { c.MetadataURL = "a\nb" },
		"callback URL":      func(c *InstallContext) { c.CallbackURL = "a\rb" },
		"token":             func(c *InstallContext) { c.CallbackToken = "a\nb" },
		"HTTP proxy":        func(c *InstallContext) { c.HTTPProxy = "a\nb" },
		"HTTPS proxy":       func(c *InstallContext) { c.HTTPSProxy = "a\nb" },
		"proxy bypass list": func(c *InstallContext) { c.NoProxy = "a\nb" },
	} {
		ctx := valid()
		change(&ctx)
		var badRequest *runnerErrors.BadRequestError
		if err := CheckOpenBSDInstallContext(ctx); !errors.As(err, &badRequest) {
			t.Fatalf("%s: want a refusal, got %v", name, err)
		}
	}
}

func TestOpenBSDWrapperKeepsProxyValuesLiteral(t *testing.T) {
	h := newOpenBSDHost(t)
	h.files["/metadata/install-script/"] = []byte("echo \"$https_proxy|$NO_PROXY\" > \"$MARKER\"\n")
	value := "$(touch " + filepath.Join(h.root, "pwned") + ")`id`\"'"
	wrapper, err := RenderRunnerInstallWrapper(context.Background(), params.OpenBSD,
		h.server.URL+"/metadata", h.server.URL+"/callbacks", openBSDTestToken,
		commonParams.ProxyConfig{NoProxy: value + ",127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	out, err := h.run(wrapper, "MARKER="+filepath.Join(h.root, "marker"))
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if got := h.read("marker"); got != "|"+value+",127.0.0.1\n" {
		t.Fatalf("proxy value was altered: %q", got)
	}
	if _, err := os.Stat(filepath.Join(h.root, "pwned")); !os.IsNotExist(err) {
		t.Fatal("a proxy value was executed")
	}
}
