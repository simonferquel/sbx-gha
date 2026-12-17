package main

import (
	"context"

	sandbox "github.com/docker/sandbox-sdk/go"
)

var networkHosts = []string{
	"github.com", "api.github.com", "pipelines.actions.githubusercontent.com",
	"results-receiver.actions.githubusercontent.com", "ghcr.io", "registry.npmjs.org", "pypi.org",
	"proxy.golang.org", "archive.ubuntu.com", "example.com",
}

const networkScript = `set +e
echo "## proxy and CA environment (userinfo removed)"
env | grep -iE 'proxy|cert|ssl_|ca_bundle|curl_ca|node_extra|requests_ca|git_ssl' | sed -E 's#(://)[^/@ ]*@#\1***@#'
echo "## /etc/sandbox-persistent.sh"; sed -E 's#(://)[^/@ ]*@#\1***@#' /etc/sandbox-persistent.sh 2>&1 | head -30
echo "## ca dir"; ls -la /usr/local/share/ca-certificates 2>&1
echo "## bundle certs: $(grep -c 'BEGIN CERTIFICATE' /etc/ssl/certs/ca-certificates.crt)"
echo "## direct exec env names (no shell) is reported separately"
for h in "$@"; do
  code=$(curl -sS -o /dev/null -m 15 -w '%{http_code} verify=%{ssl_verify_result}' "https://$h/" 2>&1 | tail -1)
  issuer=$(echo | timeout 15 openssl s_client -connect "$h:443" -servername "$h" 2>/dev/null | openssl x509 -noout -issuer 2>/dev/null | cut -c1-90)
  echo "curl https://$h -> $code | issuer: ${issuer:-none}"
done
echo "## http (apt style)"; curl -sS -o /dev/null -m 15 -w 'http://archive.ubuntu.com -> %{http_code}\n' http://archive.ubuntu.com/ubuntu/dists/noble/Release 2>&1 | tail -1
echo "## apt-get update"; sudo -n apt-get update 2>&1 | tail -4
echo "## git"; timeout 30 git ls-remote https://github.com/actions/runner HEAD 2>&1 | cut -c1-80 | tail -2
echo "## node"; node --version
node -e "fetch('https://api.github.com/').then(r=>console.log('node default ->',r.status)).catch(e=>console.log('node default -> ERR',(e.cause&&(e.cause.code||e.cause.message))||e.message))" 2>&1 | grep -v Warning
NODE_EXTRA_CA_CERTS=/etc/ssl/certs/ca-certificates.crt node -e "fetch('https://api.github.com/').then(r=>console.log('node extra-ca ->',r.status)).catch(e=>console.log('node extra-ca -> ERR',(e.cause&&(e.cause.code||e.cause.message))||e.message))" 2>&1 | grep -v Warning
echo "## dotnet"; dotnet-https-probe https://api.github.com/ 2>&1 | tail -2
SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt dotnet-https-probe https://api.github.com/ 2>&1 | tail -2
echo "## pypi/npm via tools"; python3 -c "import urllib.request;print('python urllib -> ',urllib.request.urlopen('https://pypi.org/simple/',timeout=15).status)" 2>&1 | tail -1
`

func checkNetwork(ctx context.Context, rep *Report) error {
	c, err := newClient(newRecorder())
	if err != nil {
		return err
	}
	variants := []struct {
		key  string
		tags []string
	}{
		{"default_policy", []string{"ubuntu"}},
		{"broad_policy_mixin", []string{"ubuntu", "net-broad"}},
	}
	for _, v := range variants {
		kitRun(ctx, c, rep, v.key, "net", sandbox.SizeMicro, kitSpecOptions(v.tags...), func(box *sandbox.Sandbox, entry map[string]any) {
			args := append([]string{"-c", networkScript, "probe"}, networkHosts...)
			cmd := box.Command("bash", args...)
			out, err := cmd.CombinedOutput(ctx)
			entry["network"] = execResult{Out: string(out), Error: describeErr(err)}
			entry["direct_exec_env"] = func() execResult {
				out, err := box.Command("env").CombinedOutput(ctx)
				return execResult{Out: scrubEnvValues(string(out)), Error: describeErr(err)}
			}()
		})
	}
	return nil
}
