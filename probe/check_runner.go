package main

import (
	"context"

	sandbox "github.com/docker/sandbox-sdk/go"
)

const runnerScript = `set +e
echo "## id"; id
echo "## runner dir"; ls -ld /home/agent/actions-runner; ls /home/agent/actions-runner | head -30
echo "## config.sh --version"; cd /home/agent/actions-runner && ./config.sh --version 2>&1 | tail -2
echo "## run.sh --version"; timeout 60 ./run.sh --version 2>&1 | tail -2
echo "## bundled node"; ls externals 2>&1; for n in externals/node*/bin/node; do echo "$n $($n --version)"; done
echo "## docker"; timeout 60 docker version --format 'client={{.Client.Version}} server={{.Server.Version}}' 2>&1
timeout 180 docker run --rm hello-world 2>&1 | head -3
echo "## sudo"; sudo -n true && echo sudo-ok
echo "## node fetch with the runner's node"
for n in externals/node*/bin/node; do $n -e "fetch('https://api.github.com/').then(r=>console.log('$n ->',r.status)).catch(e=>console.log('$n -> ERR',(e.cause&&(e.cause.code||e.cause.message))||e.message))"; done
echo "## curl"; for h in github.com pipelines.actions.githubusercontent.com results-receiver.actions.githubusercontent.com; do echo "$h $(curl -sS -o /dev/null -m 15 -w '%{http_code}' https://$h/ 2>&1 | tail -1)"; done
echo "## env names"; env | cut -d= -f1 | sort | tr '\n' ' '
`

func checkRunner(ctx context.Context, rep *Report) error {
	c, err := newClient(newRecorder())
	if err != nil {
		return err
	}
	variants := []struct {
		key  string
		tags []string
	}{
		{"runner_workload_only", []string{"runner-base"}},
		{"runner_with_dockerd_mixin", []string{"runner-base", "runner-dockerd"}},
	}
	for _, v := range variants {
		kitRun(ctx, c, rep, v.key, "runner", sandbox.SizeSmall, kitSpecOptions(v.tags...), func(box *sandbox.Sandbox, entry map[string]any) {
			entry["probe"] = sh(ctx, box, "", runnerScript)
			entry["user_override_root"] = sh(ctx, box, "0", "id -un")
		})
	}
	return nil
}
