package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	sandbox "github.com/docker/sandbox-sdk/go"
)

func kitSpecOptions(tags ...string) []sandbox.SpecOption {
	opts := make([]sandbox.SpecOption, 0, len(tags))
	for _, tag := range tags {
		opts = append(opts, sandbox.WithSpecKit(kitRef(tag)))
	}
	return opts
}

func pushedDigest(stem string) string {
	file, err := os.Open(filepath.Join(outDir(), "kit-digests.txt"))
	if err != nil {
		return ""
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	digest := ""
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) >= 2 && fields[0] == stem && strings.HasPrefix(fields[1], "sha256:") {
			digest = fields[1]
		}
	}
	return digest
}

// kitRun resolves a composition, creates a sandbox from it, runs fn, and deletes the sandbox.
func kitRun(ctx context.Context, c *sandbox.Client, rep *Report, key, suffix string, size sandbox.Size, extra []sandbox.SpecOption, fn func(box *sandbox.Sandbox, entry map[string]any)) {
	entry := map[string]any{}
	defer func() { rep.Set(key, entry) }()
	comp, err := c.Kits.Resolve(ctx, sandbox.NewSpec(extra...))
	if err != nil {
		entry["resolve_error"] = describeErr(err)
	} else {
		entry["resolve"] = describeComposition(comp)
	}
	box, timing, err := createBox(ctx, c, suffix, probeSpecOptions(size, 10*time.Minute, extra...))
	entry["create"] = timing
	if err != nil {
		entry["create_error"] = describeErr(err)
		rep.Logf("%s: create refused/failed: %s", key, describeErr(err))
		return
	}
	entry["info"] = boxInfo(box)
	fn(box, entry)
	deleteMs, err := deleteTimed(ctx, box)
	entry["delete_ms"] = deleteMs
	entry["delete_error"] = describeErr(err)
	rep.Logf("%s done: create=%dms", key, timing.ReadyMs)
}

const identityScript = `id; echo "sudo -n true: $(sudo -n true 2>&1 && echo ok)"; echo "home=$HOME shell=$SHELL"; grep PRETTY_NAME /etc/os-release; command -v dotnet-https-probe docker node git curl openssl; uname -m; echo "BASH_ENV=${BASH_ENV:-}"; ls -ld /home/agent /home/agent/workspace`

func checkCustomKit(ctx context.Context, rep *Report) error {
	c, err := newClient(newRecorder())
	if err != nil {
		return err
	}
	for i := 1; i <= 3; i++ {
		kitRun(ctx, c, rep, fmt.Sprintf("by_tag_%d", i), "kit-tag", sandbox.SizeMicro, kitSpecOptions("ubuntu"), func(box *sandbox.Sandbox, entry map[string]any) {
			entry["first_exec"] = sh(ctx, box, "", "true")
			if i == 1 {
				entry["identity_default_user"] = sh(ctx, box, "", identityScript)
				for _, kitName := range []string{"sbx-gha", "ubuntu", "probe-ubuntu", "simonferquel/sbx-gha", "docker.io/simonferquel/sbx-gha", kitRef("ubuntu"), kitRepo() + ":probe-ubuntu", "shell"} {
					entry["list_by_kit_name:"+kitName] = listNames(ctx, c, sandbox.ListSandboxesOptions{KitName: kitName})
				}
				entry["root_via_cmd_user"] = sh(ctx, box, "0", "id; echo $HOME")
				entry["uid_1000_via_cmd_user"] = sh(ctx, box, "1000", "id")
				entry["exec_without_shell"] = func() execResult {
					cmd := box.Command("id")
					out, err := cmd.CombinedOutput(ctx)
					return execResult{Out: string(out), Error: describeErr(err)}
				}()
			}
		})
	}
	if digest := pushedDigest("ubuntu"); digest != "" {
		ref := "oci://" + kitRepo() + "@" + digest
		kitRun(ctx, c, rep, "by_digest", "kit-digest", sandbox.SizeMicro, []sandbox.SpecOption{sandbox.WithSpecKit(ref)}, func(box *sandbox.Sandbox, entry map[string]any) {
			entry["ref_used"] = ref
			entry["first_exec"] = sh(ctx, box, "", "id -un")
		})
	} else {
		rep.Set("by_digest", "no digest recorded for ubuntu")
	}
	kitRun(ctx, c, rep, "by_tag_and_same_repo_mixin", "kit-mixin", sandbox.SizeMicro, kitSpecOptions("ubuntu", "home-file"), func(box *sandbox.Sandbox, entry map[string]any) {
		entry["file"] = sh(ctx, box, "", "ls -l /home/agent/probe-a.txt; cat /home/agent/probe-a.txt")
	})
	kitRun(ctx, c, rep, "nonexistent_tag", "kit-missing", sandbox.SizeMicro, kitSpecOptions("does-not-exist"), func(*sandbox.Sandbox, map[string]any) {})
	return nil
}

const dockerScript = `set +e
echo "## id"; id
echo "## socket"; ls -l /var/run/docker.sock 2>&1
echo "## docker version"; timeout 60 docker version --format 'client={{.Client.Version}} server={{.Server.Version}}' 2>&1
echo "## hello-world"; timeout 180 docker run --rm hello-world 2>&1 | head -4; echo "exit=${PIPESTATUS[0]}"
echo "## build"; printf 'FROM busybox:stable\nRUN echo built-in-sandbox\n' | timeout 180 docker build -t smoke - 2>&1 | tail -4; echo "exit=${PIPESTATUS[1]}"
echo "## published port"; timeout 180 docker run -d --name web -p 18080:80 nginx:alpine 2>&1 | tail -2
for i in 1 2 3 4 5 6 7 8; do code=$(curl -s -o /dev/null -m 3 -w '%{http_code}' http://127.0.0.1:18080/); [ "$code" = 200 ] && break; sleep 1; done
echo "curl published port: $code"
echo "## engine hints"; pgrep -a dockerd | cut -c1-120; ls /var/lib/docker 2>&1 | head -3
`

func checkDocker(ctx context.Context, rep *Report) error {
	c, err := newClient(newRecorder())
	if err != nil {
		return err
	}
	variants := []struct {
		key  string
		tags []string
	}{
		{"a_dockerd_in_workload", []string{"ubuntu-dockerd"}},
		{"b_dockerd_in_mixin", []string{"ubuntu", "dockerd"}},
		{"c_baseline_no_dockerd", []string{"ubuntu"}},
	}
	for _, v := range variants {
		kitRun(ctx, c, rep, v.key, "docker", sandbox.SizeSmall, kitSpecOptions(v.tags...), func(box *sandbox.Sandbox, entry map[string]any) {
			entry["docker"] = sh(ctx, box, "", dockerScript)
		})
	}
	return nil
}

const mixinProbeCommon = `echo "## agent user: $(id -un)"`

func checkMixins(ctx context.Context, rep *Report) error {
	c, err := newClient(newRecorder())
	if err != nil {
		return err
	}
	type mixinCase struct {
		key, mixin, script string
		restart            bool
	}
	cases := []mixinCase{
		{"a_file_under_home", "home-file", `ls -ln /home/agent/probe-a.txt; cat /home/agent/probe-a.txt; ls -ldn /home/agent`, false},
		{"b_file_outside_home", "outside-file", `ls -l /usr/local/bin/probe-x; /usr/local/bin/probe-x`, false},
		{"c_symlink_under_home", "symlink", `ls -l /home/agent/ | grep probe; cat /home/agent/probe-link`, false},
		{"d1_install_hook_no_policy", "install-hook", `cat /var/log/probe-install.log; command -v cowsay; /usr/games/cowsay hi 2>&1 | head -3`, false},
		{"d2_install_hook_with_install_allow", "install-hook-net", `cat /var/log/probe-install-net.log; command -v cowsay`, false},
		{"e_startup_hook", "startup-hook", `ls -l /tmp/probe-startup-*.log; cat /tmp/probe-startup-*.log`, true},
		{"f_mixin_env", "env", `echo "bash -c: PROBE_MIXIN_ENV=${PROBE_MIXIN_ENV:-unset}"; echo "login shell: $(bash -lc 'echo ${PROBE_MIXIN_ENV:-unset}')"; echo "pid1 environ has it: $(tr '\0' '\n' < /proc/1/environ 2>/dev/null | grep -c '^PROBE_MIXIN_ENV=')"; cat /home/agent/probe-env.txt`, false},
	}
	for _, mc := range cases {
		mc := mc
		kitRun(ctx, c, rep, "mixin_"+mc.key, "mixin-"+strings.SplitN(mc.key, "_", 2)[0], sandbox.SizeMicro, kitSpecOptions("ubuntu", mc.mixin), func(box *sandbox.Sandbox, entry map[string]any) {
			entry["probe"] = sh(ctx, box, "", mc.script)
			if mc.key == "f_mixin_env" {
				entry["direct_env_command"] = func() execResult {
					out, err := box.Command("printenv", "PROBE_MIXIN_ENV").CombinedOutput(ctx)
					return execResult{Out: string(out), Error: describeErr(err)}
				}()
			}
			if mc.restart {
				stopStart := time.Now()
				entry["stop_error"] = describeErr(box.Stop(ctx))
				entry["start_error"] = describeErr(box.Start(ctx))
				entry["stop_start_ms"] = time.Since(stopStart).Milliseconds()
				entry["probe_after_restart"] = sh(ctx, box, "", mc.script)
			}
		})
	}
	return nil
}
