package templates

import (
	"bytes"
	"context"
	"flag"
	"os"
	"path/filepath"
	"testing"

	commonParams "github.com/cloudbase/garm-provider-common/params"
	"github.com/cloudbase/garm/params"
)

var updateGolden = flag.Bool("update", false, "rewrite the golden files")

// TestLinuxWindowsGolden pins the Linux and Windows default templates and
// wrappers. The golden files were generated before OpenBSD support was added,
// so any byte of difference is a regression for those platforms.
func TestLinuxWindowsGolden(t *testing.T) {
	outputs := map[string][]byte{}
	proxy := commonParams.ProxyConfig{
		HTTPProxy:  "http://user:pass@proxy.example.com:3128",
		HTTPSProxy: "http://proxy.example.com:3128",
		NoProxy:    "localhost,127.0.0.1",
	}
	for _, osType := range []commonParams.OSType{commonParams.Linux, commonParams.Windows} {
		for _, forge := range []params.EndpointType{params.GithubEndpointType, params.GiteaEndpointType} {
			data, err := GetTemplateContent(osType, forge)
			if err != nil {
				t.Fatalf("GetTemplateContent(%s, %s): %v", osType, forge, err)
			}
			outputs["template_"+string(forge)+"_"+string(osType)] = data
		}
		for name, cfg := range map[string]commonParams.ProxyConfig{"plain": {}, "proxy": proxy} {
			data, err := RenderRunnerInstallWrapper(context.Background(), osType,
				"https://garm.example.com/api/v1/metadata", "https://garm.example.com/api/v1/callbacks",
				"golden-token", cfg)
			if err != nil {
				t.Fatalf("RenderRunnerInstallWrapper(%s, %s): %v", osType, name, err)
			}
			outputs["wrapper_"+string(osType)+"_"+name] = data
		}
	}

	for name, got := range outputs {
		path := filepath.Join("testdata", "golden", name+".golden")
		if *updateGolden {
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, got, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s differs from its golden file", name)
		}
	}
}
