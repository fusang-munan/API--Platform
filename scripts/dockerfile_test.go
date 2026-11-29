package scripts

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestProductionBuildUsesPersistentGoCaches(t *testing.T) {
	_, filename, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("resolve test file path")
	}

	repositoryRoot := filepath.Clean(filepath.Join(filepath.Dir(filename), ".."))
	dockerfile := readNormalizedFile(t, filepath.Join(repositoryRoot, "Dockerfile"))
	deployScript := readNormalizedFile(t, filepath.Join(repositoryRoot, "scripts", "deploy.sh"))

	moduleCache := "--mount=type=cache,id=nebula-go-mod,target=/go/pkg/mod,sharing=locked"
	buildCache := "--mount=type=cache,id=nebula-go-build,target=/root/.cache/go-build,sharing=locked"

	if !strings.Contains(dockerfile, "RUN "+moduleCache+" go mod download") {
		t.Fatal("go mod download must use the persistent module cache")
	}
	if !strings.Contains(dockerfile, "RUN "+moduleCache+" "+buildCache+" test -n \"$VERSION\"") {
		t.Fatal("Go binary compilation must use the persistent module and build caches")
	}
	if !strings.Contains(deployScript, "export DOCKER_BUILDKIT=1") {
		t.Fatal("production deployment must explicitly enable BuildKit")
	}
}

func TestProductionDeploymentUsesDirectTunnelAndCompatibleSeccomp(t *testing.T) {
	_, filename, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("resolve test file path")
	}

	repositoryRoot := filepath.Clean(filepath.Join(filepath.Dir(filename), ".."))
	compose := readNormalizedFile(t, filepath.Join(repositoryRoot, "compose.production.yaml"))
	composeRaw, err := os.ReadFile(filepath.Join(repositoryRoot, "compose.production.yaml"))
	if err != nil {
		t.Fatalf("read compose.production.yaml: %v", err)
	}
	deployScript := readNormalizedFile(t, filepath.Join(repositoryRoot, "scripts", "production-release.sh"))
	ciDeployScript := readNormalizedFile(t, filepath.Join(repositoryRoot, "scripts", "ci-deploy.sh"))
	profilePath := filepath.Join(repositoryRoot, "deploy", "docker-default-seccomp-v26.1.4-enosys.json")
	profile := readNormalizedFile(t, profilePath)

	for _, content := range []string{compose, deployScript} {
		if strings.Contains(strings.ToLower(content), "mihomo") || strings.Contains(content, "127.0.0.1:7890") {
			t.Fatal("production deployment must not retain the removed Mihomo path")
		}
	}
	cloudflaredNetworks, fixedTunnel := composeServiceNetworks(string(composeRaw), "cloudflared")
	if strings.Join(cloudflaredNetworks, ",") != "edge" || !fixedTunnel ||
		strings.Contains(compose, "network_mode: service:") || strings.Contains(compose, "mihomo") {
		t.Fatal("cloudflared must connect directly through the production edge network")
	}
	if !strings.Contains(compose, "seccomp=/opt/nebula-api/deploy/docker-default-seccomp-v26.1.4-enosys.json") {
		t.Fatal("production postgres must use the versioned ENOSYS seccomp profile")
	}
	if !strings.Contains(deployScript, "wait_for_service maintenance healthy") ||
		!strings.Contains(compose, "nebula-maintenance\", \"healthcheck") {
		t.Fatal("production deployment must require a healthy maintenance worker")
	}
	if !strings.Contains(deployScript, "wait_for_service provider-catalog running") {
		t.Fatal("production deployment must start the provider catalog worker")
	}
	if !strings.Contains(ciDeployScript, "git -C \"$runner_root\" archive") ||
		!strings.Contains(ciDeployScript, "sha256sum --check --status") ||
		strings.Contains(ciDeployScript, `rm -rf -- '$remote_root'`) {
		t.Fatal("source synchronization must verify a staged archive and preserve the active release")
	}
	if !strings.Contains(profile, `"defaultAction": "SCMP_ACT_ERRNO"`) || !strings.Contains(profile, `"defaultErrnoRet": 38`) {
		t.Fatal("seccomp profile must preserve syscall denial with ENOSYS compatibility")
	}
}

func TestProductionWiresSecurityRotationAndRequestLimits(t *testing.T) {
	_, filename, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("resolve test file path")
	}

	repositoryRoot := filepath.Clean(filepath.Join(filepath.Dir(filename), ".."))
	fetchScript, err := os.ReadFile(filepath.Join(repositoryRoot, "scripts", "fetch-production-configuration.sh"))
	if err != nil {
		t.Fatalf("read fetch-production-configuration.sh: %v", err)
	}
	composeRaw, err := os.ReadFile(filepath.Join(repositoryRoot, "compose.production.yaml"))
	if err != nil {
		t.Fatalf("read compose.production.yaml: %v", err)
	}
	catalogMain := readNormalizedFile(t, filepath.Join(repositoryRoot, "cmd", "providercatalog", "main.go"))

	rotation := []string{
		"API_KEY_HASH_PEPPER_NEXT",
		"API_KEY_HASH_PEPPER_WRITE_NEXT",
		"PROVIDER_CREDENTIAL_ENCRYPTION_KEY_NEXT",
		"PROVIDER_CREDENTIAL_ENCRYPTION_KEY_WRITE_NEXT",
	}
	limits := []string{
		"HTTP_TRUSTED_PROXY_CIDRS",
		"CONTROL_MAX_REQUEST_BYTES",
		"CONTROL_REQUEST_BODY_TIMEOUT_SECONDS",
		"GATEWAY_MAX_REQUEST_BYTES",
		"GATEWAY_REQUEST_BODY_TIMEOUT_SECONDS",
	}
	secrets := append(append([]string{}, rotation...), limits...)

	whitelist := string(fetchScript)
	for _, name := range append(secrets, "DATABASE_RUNTIME_URL") {
		if !strings.Contains(whitelist, "\n  "+name+"\n") {
			t.Fatalf("Doppler whitelist must request %s", name)
		}
	}

	anchor := yamlBlock(string(composeRaw), "x-application-environment: &application-environment")
	if anchor == "" {
		t.Fatal("compose.production.yaml must define the shared application environment anchor")
	}
	for _, name := range secrets {
		if !strings.Contains(anchor, "  "+name+":") {
			t.Fatalf("shared application environment must pass %s", name)
		}
	}

	backend := yamlBlock(string(composeRaw), "  backend:")
	if !strings.Contains(backend, "<<: *application-environment") ||
		!strings.Contains(backend, "DATABASE_URL: ${DATABASE_RUNTIME_URL:-}") {
		t.Fatal("backend must use the shared environment and the runtime database role")
	}

	catalog := yamlBlock(string(composeRaw), "  provider-catalog:")
	for _, name := range []string{
		"PROVIDER_CREDENTIAL_ENCRYPTION_KEY",
		"PROVIDER_CREDENTIAL_ENCRYPTION_KEY_NEXT",
		"PROVIDER_CREDENTIAL_ENCRYPTION_KEY_WRITE_NEXT",
	} {
		if !strings.Contains(catalog, "  "+name+":") {
			t.Fatalf("provider-catalog must pass %s", name)
		}
	}
	if !strings.Contains(catalogMain, "WriteNextEncrypted: cfg.WriteNextProviderEncryptionKey") {
		t.Fatal("provider-catalog must honor the provider credential write-next rotation switch")
	}
}

func yamlBlock(contents, header string) string {
	lines := strings.Split(contents, "\n")
	start := -1
	for index, line := range lines {
		if line == header {
			start = index
			break
		}
	}
	if start < 0 {
		return ""
	}
	indent := len(lines[start]) - len(strings.TrimLeft(lines[start], " "))
	var block strings.Builder
	for index := start + 1; index < len(lines); index++ {
		line := lines[index]
		if strings.TrimSpace(line) == "" {
			continue
		}
		if len(line)-len(strings.TrimLeft(line, " ")) <= indent {
			break
		}
		block.WriteString(line)
		block.WriteString("\n")
	}
	return block.String()
}

func composeServiceNetworks(contents, service string) ([]string, bool) {
	lines := strings.Split(contents, "\n")
	serviceLine := "  " + service + ":"
	start := -1
	for index, line := range lines {
		if line == serviceLine {
			start = index
			break
		}
	}
	if start < 0 {
		return nil, false
	}
	end := len(lines)
	for index := start + 1; index < len(lines); index++ {
		if len(lines[index]) >= 2 && lines[index][0] == ' ' && lines[index][1] == ' ' &&
			(len(lines[index]) == 2 || lines[index][2] != ' ') {
			end = index
			break
		}
	}
	networkIndent := "    "
	networkIndex := -1
	for index := start + 1; index < end; index++ {
		if strings.HasPrefix(lines[index], networkIndent+"networks:") {
			networkIndex = index
			break
		}
	}
	if networkIndex < 0 {
		return nil, false
	}
	inline := strings.TrimSpace(strings.TrimPrefix(lines[networkIndex], networkIndent+"networks:"))
	if strings.HasPrefix(inline, "[") && strings.HasSuffix(inline, "]") {
		names := strings.Split(strings.TrimSuffix(strings.TrimPrefix(inline, "["), "]"), ",")
		for index := range names {
			names[index] = strings.TrimSpace(names[index])
		}
		return names, false
	}
	if inline != "" {
		return nil, false
	}
	var names []string
	fixedTunnel := false
	for index := networkIndex + 1; index < end; index++ {
		line := lines[index]
		if len(line) <= 6 || line[:6] != "      " {
			if len(names) > 0 || strings.TrimSpace(line) != "" {
				break
			}
			continue
		}
		if len(line) > 6 && line[6] == ' ' {
			if strings.TrimSpace(line) == "ipv4_address: 172.31.10.2" {
				fixedTunnel = true
			}
			continue
		}
		name := strings.TrimSuffix(strings.TrimSpace(line), ":")
		if name != "" {
			names = append(names, name)
		}
	}
	return names, fixedTunnel
}

func readNormalizedFile(t *testing.T, path string) string {
	t.Helper()

	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}

	normalized := strings.ReplaceAll(string(contents), "\\\r\n", " ")
	normalized = strings.ReplaceAll(normalized, "\\\n", " ")
	return strings.Join(strings.Fields(normalized), " ")
}
