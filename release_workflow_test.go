package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/goccy/go-yaml"
)

// These tests read the real .github/workflows/release.yaml and pin the wiring
// that BR-022 AC-9 depends on: the build uses the verified tag checkout as an
// explicit context, the image is verified from its pushed digest, and only
// that verified digest reaches the deploy job. The scripts' behavior is tested
// in .github/scripts/*_test.sh; the real-registry rehearsal is
// .github/scripts/rehearse-release-path.sh.

type workflowStep struct {
	ID   string            `yaml:"id"`
	Name string            `yaml:"name"`
	If   string            `yaml:"if"`
	Uses string            `yaml:"uses"`
	Run  string            `yaml:"run"`
	Env  map[string]string `yaml:"env"`
	With map[string]any    `yaml:"with"`
}

type workflowJob struct {
	Uses        string            `yaml:"uses"`
	Permissions any               `yaml:"permissions"`
	Needs       any               `yaml:"needs"`
	If          string            `yaml:"if"`
	Outputs     map[string]string `yaml:"outputs"`
	Steps       []workflowStep    `yaml:"steps"`
}

func loadReleaseWorkflow(t *testing.T) map[string]workflowJob {
	t.Helper()
	raw, err := os.ReadFile(".github/workflows/release.yaml")
	if err != nil {
		t.Fatalf("read release workflow: %v", err)
	}
	var wf struct {
		Jobs map[string]workflowJob `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(raw, &wf); err != nil {
		t.Fatalf("parse release workflow: %v", err)
	}
	for _, job := range []string{"release", "build", "deploy"} {
		if _, ok := wf.Jobs[job]; !ok {
			t.Fatalf("release workflow has no %q job", job)
		}
	}
	return wf.Jobs
}

// stepIndex returns the position of the step with the given id, or fails.
func stepIndex(t *testing.T, steps []workflowStep, id string) int {
	t.Helper()
	for i, s := range steps {
		if s.ID == id {
			return i
		}
	}
	t.Fatalf("no step with id %q", id)
	return -1
}

// runStepIndex returns the position of the first step after the given
// position whose run command contains every fragment.
func runStepIndex(t *testing.T, steps []workflowStep, after int, fragments ...string) int {
	t.Helper()
	for i := after + 1; i < len(steps); i++ {
		ok := steps[i].Run != ""
		for _, f := range fragments {
			ok = ok && strings.Contains(steps[i].Run, f)
		}
		if ok {
			return i
		}
	}
	t.Fatalf("no step after #%d runs %v", after, fragments)
	return -1
}

func needsList(j workflowJob) []string {
	switch v := j.Needs.(type) {
	case string:
		return []string{v}
	case []any:
		out := make([]string, 0, len(v))
		for _, n := range v {
			out = append(out, n.(string))
		}
		return out
	}
	return nil
}

func withString(t *testing.T, s workflowStep, key string) string {
	t.Helper()
	v, ok := s.With[key].(string)
	if !ok {
		t.Fatalf("step %q has no string input %q (got %v)", s.Name, key, s.With[key])
	}
	return v
}

// BR-022 AC-6: every action and reusable workflow stays pinned to a full SHA.
func TestReleaseWorkflow_EveryUsesIsPinnedToFullSHA(t *testing.T) {
	pinned := regexp.MustCompile(`^[\w.-]+/[\w./-]+@[0-9a-f]{40}$`)
	for name, job := range loadReleaseWorkflow(t) {
		if job.Uses != "" && !pinned.MatchString(job.Uses) {
			t.Errorf("job %s uses %q, not pinned to a 40-character SHA", name, job.Uses)
		}
		for _, s := range job.Steps {
			if s.Uses != "" && !pinned.MatchString(s.Uses) {
				t.Errorf("job %s step %q uses %q, not pinned to a 40-character SHA", name, s.Name, s.Uses)
			}
		}
	}
}

// BR-022 AC-9: the build reads the verified checkout of the release tag, and
// nothing after the build can change what that checkout was.
func TestReleaseWorkflow_BuildUsesVerifiedTagCheckoutAsExplicitContext(t *testing.T) {
	steps := loadReleaseWorkflow(t)["build"].Steps

	checkout := -1
	for i, s := range steps {
		if strings.HasPrefix(s.Uses, "actions/checkout@") {
			checkout = i
			break
		}
	}
	if checkout < 0 {
		t.Fatal("build job has no checkout")
	}
	co := steps[checkout]
	if got := co.With["ref"]; got != "refs/tags/${{ needs.release.outputs.tag }}" {
		t.Errorf("checkout ref = %v, want the release tag", got)
	}
	if got := co.With["persist-credentials"]; got != false {
		t.Errorf("checkout persist-credentials = %v, want false", got)
	}

	source := stepIndex(t, steps, "source")
	if !strings.Contains(steps[source].Run, "verify-release-source.sh") {
		t.Errorf("source step runs %q, want verify-release-source.sh", steps[source].Run)
	}
	build := stepIndex(t, steps, "build_push")
	if !(checkout < source && source < build) {
		t.Errorf("order: checkout %d, source verification %d, build %d; want checkout < verification < build", checkout, source, build)
	}

	bp := steps[build]
	if !strings.HasPrefix(bp.Uses, "docker/build-push-action@") {
		t.Fatalf("build step uses %q", bp.Uses)
	}
	// Without an explicit path context the action builds the Git ref that
	// triggered the run, not the tag (BR-022 amendment status).
	if got := bp.With["context"]; got != "." {
		t.Errorf("build context = %v, want the workspace (.)", got)
	}
	if got := bp.With["file"]; got != "./Dockerfile" {
		t.Errorf("build file = %v, want ./Dockerfile", got)
	}
	if got := bp.With["push"]; got != true {
		t.Errorf("build push = %v, want true", got)
	}
	for _, key := range []string{"provenance", "sbom", "load", "no-cache"} {
		if _, ok := bp.With[key]; ok {
			t.Errorf("build sets %q; attestations and the registry push stay as they were", key)
		}
	}
	if args := withString(t, bp, "build-args"); !strings.Contains(args, "VERSION=${{ needs.release.outputs.tag }}") {
		t.Errorf("build-args %q do not embed the release tag as VERSION", args)
	}
	labels := withString(t, bp, "labels")
	for _, want := range []string{
		"org.opencontainers.image.version=${{ needs.release.outputs.tag }}",
		"org.opencontainers.image.revision=${{ steps.source.outputs.commit }}",
	} {
		if !strings.Contains(labels, want) {
			t.Errorf("labels %q lack %q", labels, want)
		}
	}
	// The baseline pushes stay: the release tag and latest, from this one step.
	// The deploy uses neither (see the deploy test), only the verified digest.
	var tags []string
	for _, line := range strings.Split(withString(t, bp, "tags"), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			tags = append(tags, line)
		}
	}
	const repoPrefix = "${{ env.IMAGE_REGISTRY }}/${{ env.IMAGE_REPOSITORY }}/${{ env.IMAGE_NAME }}:"
	wantTags := []string{repoPrefix + "${{ needs.release.outputs.tag }}", repoPrefix + "latest"}
	if strings.Join(tags, "|") != strings.Join(wantTags, "|") {
		t.Errorf("build tags = %q, want exactly %q", tags, wantTags)
	}

	after := runStepIndex(t, steps, build, "verify-release-source.sh")
	if !strings.Contains(steps[after].Env["EXPECTED_COMMIT"], "steps.source.outputs.commit") {
		t.Errorf("post-build source check does not compare against the commit verified before the build: %v", steps[after].Env)
	}
}

// BR-022 AC-9: the pushed digest is verified from the registry, and only a
// run that verified it publishes the digest the deploy job receives.
func TestReleaseWorkflow_OnlyTheVerifiedDigestIsABuildOutput(t *testing.T) {
	build := loadReleaseWorkflow(t)["build"]
	steps := build.Steps

	if len(build.Outputs) != 1 || build.Outputs["digest"] != "${{ steps.verify_image.outputs.digest }}" {
		t.Errorf("build outputs = %v, want only digest from steps.verify_image", build.Outputs)
	}

	push := stepIndex(t, steps, "build_push")
	verify := stepIndex(t, steps, "verify_image")
	afterSource := runStepIndex(t, steps, push, "verify-release-source.sh")
	if !(push < afterSource && afterSource < verify) {
		t.Errorf("order: build %d, post-build source check %d, image verification %d", push, afterSource, verify)
	}
	v := steps[verify]
	if !strings.Contains(v.Run, "verify-release-image.sh") || v.If != "" {
		t.Errorf("verification step must run verify-release-image.sh unconditionally: run %q if %q", v.Run, v.If)
	}
	want := map[string]string{
		"BUILD_DIGEST":    "${{ steps.build_push.outputs.digest }}",
		"EXPECTED_COMMIT": "${{ steps.source.outputs.commit }}",
		"RELEASE_TAG":     "${{ needs.release.outputs.tag }}",
	}
	for k, w := range want {
		if v.Env[k] != w {
			t.Errorf("verification env %s = %q, want %q", k, v.Env[k], w)
		}
	}

	// No step may let a failed or skipped check continue.
	for i, s := range steps {
		if strings.Contains(s.If, "always()") || strings.Contains(s.If, "failure()") || strings.Contains(s.If, "cancelled()") {
			t.Errorf("build step #%d %q overrides failure handling with %q", i, s.Name, s.If)
		}
	}

	// The one build step is the only registry push: nothing retags or pushes
	// after (or around) the verification, and nothing follows it.
	for i, s := range steps {
		for _, cmd := range []string{"imagetools create", "docker push", "docker tag"} {
			if strings.Contains(s.Run, cmd) {
				t.Errorf("build step #%d %q runs %q; only the build step pushes", i, s.Name, cmd)
			}
		}
	}
	if verify != len(steps)-1 {
		t.Errorf("image verification is step #%d of %d; no step may follow it", verify, len(steps))
	}
}

// BR-022 AC-9: a failed build job stops the deploy, and the deploy uses the
// build job's verified digest without resolving a tag again.
func TestReleaseWorkflow_DeployUsesOnlyTheVerifiedDigest(t *testing.T) {
	deploy := loadReleaseWorkflow(t)["deploy"]

	needs := strings.Join(needsList(deploy), ",")
	if !strings.Contains(needs, "build") {
		t.Errorf("deploy needs %q; it must need build", needs)
	}
	// A condition without a status function gets an implicit success(), so a
	// failed build skips the deploy. These would lift that.
	for _, fn := range []string{"always()", "failure()", "cancelled()", "!success()"} {
		if strings.Contains(deploy.If, fn) {
			t.Errorf("deploy if %q contains %s, which lets it run after a failed build", deploy.If, fn)
		}
	}

	image := stepIndex(t, deploy.Steps, "image")
	if got := deploy.Steps[image].Env["BUILD_DIGEST"]; got != "${{ needs.build.outputs.digest }}" {
		t.Errorf("image reference digest = %q, want needs.build.outputs.digest", got)
	}
	if run := deploy.Steps[image].Run; !strings.Contains(run, ":${RELEASE_TAG}@${BUILD_DIGEST}") || strings.Contains(run, "latest") {
		t.Errorf("image reference is composed as %q, want <repo>:<tag>@<verified digest> and never latest", run)
	}
	deployStep := -1
	for i, s := range deploy.Steps {
		if strings.HasPrefix(s.Uses, "azure/k8s-deploy@") {
			deployStep = i
			if got := strings.TrimSpace(withString(t, s, "images")); got != "${{ steps.image.outputs.ref }}" {
				t.Errorf("k8s-deploy images = %q, want the composed digest reference", got)
			}
		}
		// The deploy job must not look a tag up again or touch the build
		// step's unverified output.
		if strings.Contains(s.Run, "imagetools") || strings.Contains(s.Run, "docker pull") || strings.Contains(s.Run, "manifest inspect") {
			t.Errorf("deploy step %q resolves an image itself: %s", s.Name, s.Run)
		}
		for _, text := range []string{s.Run, s.Env["BUILD_DIGEST"], s.Env["EXPECTED_IMAGE"]} {
			if strings.Contains(text, "build_push") {
				t.Errorf("deploy step %q refers to the unverified build step output", s.Name)
			}
		}
		if strings.HasPrefix(s.Uses, "actions/checkout@") && s.With["persist-credentials"] != false {
			t.Errorf("deploy checkout persist-credentials = %v, want false", s.With["persist-credentials"])
		}
	}
	if deployStep < 0 || deployStep < image {
		t.Errorf("k8s-deploy at %d must come after the image reference step at %d", deployStep, image)
	}
}

// The scripts the workflow runs exist in the repository and are not empty.
func TestReleaseWorkflow_ScriptsExist(t *testing.T) {
	for _, f := range []string{
		".github/scripts/verify-release-source.sh",
		".github/scripts/verify-release-image.sh",
		".github/scripts/verify-deployed-pod.sh",
	} {
		info, err := os.Stat(f)
		if err != nil || info.Size() == 0 {
			t.Errorf("%s missing or empty: %v", f, err)
		}
	}
}

// --- fail-closed inputs of the deploy job and the release decision ----------

// workflowEnv is the workflow-level env block (IMAGE_REGISTRY and friends).
func workflowEnv(t *testing.T) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(".github/workflows/release.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var wf struct {
		Env map[string]string `yaml:"env"`
	}
	if err := yaml.Unmarshal(raw, &wf); err != nil {
		t.Fatal(err)
	}
	return wf.Env
}

var needsExpr = regexp.MustCompile(`\$\{\{\s*needs\.([\w-]+)\.outputs\.(\w+)\s*\}\}`)

// resolveNeeds substitutes ${{ needs.<job>.outputs.<name> }} the way Actions
// does: an output the job never set is the empty string, not an error.
func resolveNeeds(expr string, outputs map[string]string) string {
	return needsExpr.ReplaceAllStringFunc(expr, func(m string) string {
		g := needsExpr.FindStringSubmatch(m)
		return outputs[g[1]+"."+g[2]]
	})
}

type scriptResult struct {
	out      string
	exitCode int
	ghOutput string
}

// runStepScript runs the real run: script of a workflow step with bash, the
// step's env resolved from the given job outputs plus the workflow env.
func runStepScript(t *testing.T, step workflowStep, outputs map[string]string) scriptResult {
	t.Helper()
	dir := t.TempDir()
	ghOut := filepath.Join(dir, "github_output")
	if err := os.WriteFile(ghOut, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "-c", step.Run)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GITHUB_OUTPUT=" + ghOut}
	for k, v := range workflowEnv(t) {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	for k, v := range step.Env {
		cmd.Env = append(cmd.Env, k+"="+resolveNeeds(v, outputs))
	}
	out, err := cmd.CombinedOutput()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("run step %q: %v", step.Name, err)
	}
	gh, _ := os.ReadFile(ghOut)
	return scriptResult{out: string(out), exitCode: code, ghOutput: string(gh)}
}

// reachedAfter models GitHub's step rule for a job: steps run in order, a
// failed step ends the job, and later steps are skipped unless their `if`
// names a status function (the tests below forbid that). It returns the
// `uses:` actions that would run when the step at index failAt fails, or all
// of them when failAt < 0.
func reachedAfter(steps []workflowStep, failAt int) []string {
	var reached []string
	for i, s := range steps {
		if failAt >= 0 && i > failAt {
			break
		}
		if s.Uses != "" {
			reached = append(reached, s.Uses)
		}
	}
	return reached
}

func containsPrefix(list []string, prefixes ...string) bool {
	for _, item := range list {
		for _, p := range prefixes {
			if strings.HasPrefix(item, p) {
				return true
			}
		}
	}
	return false
}

const (
	goodTag    = "v4.13.0"
	goodDigest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
)

// BR-022 AC-9: the deploy job's first step rejects a missing or malformed
// verified digest or release tag before any checkout, secret, Tailscale or
// Kubernetes step can run. A job output that was never set reaches the job as
// an empty string; the producing job still succeeds.
func TestReleaseWorkflow_DeployRejectsMissingOrMalformedInputsBeforeAnyDeployAction(t *testing.T) {
	deploy := loadReleaseWorkflow(t)["deploy"]
	steps := deploy.Steps

	if len(steps) == 0 || steps[0].ID != "image" || !strings.Contains(steps[0].Run, "exit 1") {
		t.Fatalf("the deploy job's first step must be the validating image step, got %+v", steps[0])
	}
	// A failed step may only stop the job if nothing can bypass it.
	for i, s := range steps {
		for _, fn := range []string{"always()", "failure()", "cancelled()", "!success()"} {
			if strings.Contains(s.If, fn) {
				t.Errorf("deploy step #%d %q has if %q and could run after a failure", i, s.Name, s.If)
			}
		}
	}
	// The validating step itself touches no action, secret or cluster, so
	// everything that does is behind it.
	if steps[0].Uses != "" || len(steps[0].With) != 0 || strings.Contains(steps[0].Run, "kubectl") || strings.Contains(steps[0].Run, "secrets.") {
		t.Errorf("the validating step must be a plain script, got %+v", steps[0])
	}
	for _, v := range steps[0].Env {
		if strings.Contains(v, "secrets.") {
			t.Errorf("the validating step reads a secret: %q", v)
		}
	}

	cases := []struct {
		name    string
		outputs map[string]string
		want    string // fragment of the error
	}{
		{"digest output missing", map[string]string{"release.tag": goodTag}, "verified image digest"},
		{"digest empty", map[string]string{"release.tag": goodTag, "build.digest": ""}, "verified image digest"},
		{"digest too short", map[string]string{"release.tag": goodTag, "build.digest": "sha256:abc"}, "verified image digest"},
		{"digest wrong algorithm", map[string]string{"release.tag": goodTag, "build.digest": "sha512:" + goodDigest[7:]}, "verified image digest"},
		{"digest upper-case hex", map[string]string{"release.tag": goodTag, "build.digest": "sha256:" + strings.ToUpper(goodDigest[7:])}, "verified image digest"},
		{"digest with trailing space", map[string]string{"release.tag": goodTag, "build.digest": goodDigest + " "}, "verified image digest"},
		{"digest with a second line", map[string]string{"release.tag": goodTag, "build.digest": goodDigest + "\nextra"}, "verified image digest"},
		{"digest is a reference", map[string]string{"release.tag": goodTag, "build.digest": "docker.io/bateau/gogear-api@" + goodDigest}, "verified image digest"},
		{"tag output missing", map[string]string{"build.digest": goodDigest}, "release tag"},
		{"tag without v", map[string]string{"release.tag": "4.13.0", "build.digest": goodDigest}, "release tag"},
		{"tag incomplete", map[string]string{"release.tag": "v4.13", "build.digest": goodDigest}, "release tag"},
		{"tag with suffix", map[string]string{"release.tag": "v4.13.0-rc1", "build.digest": goodDigest}, "release tag"},
		{"both missing", map[string]string{}, "release tag"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res := runStepScript(t, steps[0], c.outputs)
			if res.exitCode == 0 {
				t.Fatalf("validation exited 0 for %v; output %q, GITHUB_OUTPUT %q", c.outputs, res.out, res.ghOutput)
			}
			if !strings.Contains(res.out, "::error::") || !strings.Contains(res.out, c.want) {
				t.Errorf("error does not say what is wrong (%q): %q", c.want, res.out)
			}
			if res.ghOutput != "" {
				t.Errorf("a rejected input still wrote an image reference: %q", res.ghOutput)
			}
			reached := reachedAfter(steps, 0)
			if len(reached) != 0 || containsPrefix(reachedAfter(steps, 0), "azure/", "tailscale/", "actions/checkout") {
				t.Errorf("after the failed first step these actions could still run: %v", reached)
			}
		})
	}

	t.Run("valid input", func(t *testing.T) {
		res := runStepScript(t, steps[0], map[string]string{"release.tag": goodTag, "build.digest": goodDigest})
		if res.exitCode != 0 {
			t.Fatalf("valid input rejected: %q", res.out)
		}
		want := "ref=docker.io/bateau/gogear-api:" + goodTag + "@" + goodDigest + "\n"
		if res.ghOutput != want {
			t.Errorf("image reference = %q, want %q (the exact verified digest)", res.ghOutput, want)
		}
		// The rest of the job is reached, in order, and uses this reference.
		reached := reachedAfter(steps, -1)
		for _, a := range []string{"azure/k8s-set-context@", "tailscale/github-action@", "azure/k8s-deploy@"} {
			if !containsPrefix(reached, a) {
				t.Errorf("valid input does not reach %s", a)
			}
		}
	})
}

// The build job reaching success with its digest output unset is exactly the
// situation above; this pins the producing side: the digest output has one
// source, and the deploy job needs the build job.
func TestReleaseWorkflow_DeployConsumesOnlyTheBuildJobsDigestOutput(t *testing.T) {
	deploy := loadReleaseWorkflow(t)["deploy"]
	var uses []string
	for _, s := range deploy.Steps {
		for _, v := range s.Env {
			if strings.Contains(v, "needs.build.outputs.") {
				uses = append(uses, v)
			}
		}
	}
	if len(uses) == 0 {
		t.Fatal("the deploy job does not read the build job's output")
	}
	for _, v := range uses {
		if v != "${{ needs.build.outputs.digest }}" {
			t.Errorf("deploy reads %q from the build job; only the verified digest output may feed it", v)
		}
	}
}

// BR-022 AC-3, AC-4: on main the release job must report an explicit decision.
// The pinned reusable workflow skips its own release job outside main/master
// and then reports success with empty outputs, which would otherwise look
// exactly like "nothing to release".
func TestReleaseWorkflow_ReleaseDecisionMustBeExplicitOnMain(t *testing.T) {
	jobs := loadReleaseWorkflow(t)
	dec, ok := jobs["release-decision"]
	if !ok {
		t.Fatal("no release-decision job")
	}
	if strings.Join(needsList(dec), ",") != "release" {
		t.Errorf("release-decision needs %v, want release", dec.Needs)
	}
	// The pinned upstream release job runs on exactly these two refs.
	if dec.If != "github.ref == 'refs/heads/main' || github.ref == 'refs/heads/master'" {
		t.Errorf("release-decision if = %q; it must cover every ref on which the pinned release job runs, main and master, and no other", dec.If)
	}
	if got := strings.Join(needsList(jobs["build"]), ","); got != "release,release-decision" {
		t.Errorf("build needs %q, want release,release-decision: a failed decision must stop the build", got)
	}
	if m, ok := dec.Permissions.(map[string]any); !ok || len(m) != 0 {
		t.Errorf("release-decision permissions = %v, want none", dec.Permissions)
	}
	for _, j := range []string{"build", "deploy"} {
		if jobs[j].If != "needs.release.outputs.released == 'true'" {
			t.Errorf("job %s if = %q; the explicit no-release path must still skip it", j, jobs[j].If)
		}
	}
	if len(dec.Steps) != 1 || strings.Contains(dec.Steps[0].If, "()") {
		t.Fatalf("release-decision steps = %+v", dec.Steps)
	}
	step := dec.Steps[0]
	out := func(released, tag string) map[string]string {
		return map[string]string{"release.released": released, "release.tag": tag}
	}

	ok1 := []struct{ name, released, tag string }{
		{"explicit no release, tag is the old latest", "false", "v4.9.6"},
		{"explicit no release, no tag", "false", ""},
		{"release with a tag", "true", goodTag},
	}
	for _, c := range ok1 {
		if res := runStepScript(t, step, out(c.released, c.tag)); res.exitCode != 0 {
			t.Errorf("%s: rejected: %q", c.name, res.out)
		}
	}
	bad := []struct{ name, released, tag string }{
		{"released output missing", "", ""},
		{"released output missing, tag present", "", goodTag},
		{"released unrecognised", "maybe", goodTag},
		{"released wrong case", "True", goodTag},
		{"released numeric", "1", goodTag},
		{"released with space", "true ", goodTag},
		{"release without a tag", "true", ""},
		{"release with a malformed tag", "true", "4.13.0"},
	}
	for _, c := range bad {
		res := runStepScript(t, step, out(c.released, c.tag))
		if res.exitCode == 0 || !strings.Contains(res.out, "::error::") {
			t.Errorf("%s: accepted (exit %d): %q", c.name, res.exitCode, res.out)
		}
	}
}

// --- the job graph: a failed release decision stops build and deploy --------

var ifAtom = regexp.MustCompile(`^\s*(\S+)\s*(==|!=)\s*'([^']*)'\s*$`)

// evalIf evaluates the only `if` forms the release workflow uses:
// `<operand> ==|!= '<literal>'` joined by || and &&, where an operand is
// github.ref or needs.<job>.outputs.<name>. Like GitHub, string comparison is
// case-insensitive. Anything else fails the test so a new form is noticed.
func evalIf(t *testing.T, expr, ref string, outputs map[string]string) bool {
	t.Helper()
	if strings.TrimSpace(expr) == "" {
		return true
	}
	for _, fn := range []string{"always()", "failure()", "cancelled()", "success()"} {
		if strings.Contains(expr, fn) {
			t.Fatalf("if %q uses %s; the graph model assumes the implicit success()", expr, fn)
		}
	}
	for _, or := range strings.Split(expr, "||") {
		all := true
		for _, atom := range strings.Split(or, "&&") {
			m := ifAtom.FindStringSubmatch(atom)
			if m == nil {
				t.Fatalf("unsupported condition %q in %q", atom, expr)
			}
			var lhs string
			switch {
			case m[1] == "github.ref":
				lhs = ref
			case strings.HasPrefix(m[1], "needs."):
				parts := strings.Split(m[1], ".")
				if len(parts) != 4 || parts[2] != "outputs" {
					t.Fatalf("unsupported operand %q", m[1])
				}
				lhs = outputs[parts[1]+"."+parts[3]]
			default:
				t.Fatalf("unsupported operand %q", m[1])
			}
			eq := strings.EqualFold(lhs, m[3])
			if (m[2] == "==") != eq {
				all = false
			}
		}
		if all {
			return true
		}
	}
	return false
}

// runGraph plays one workflow run: the release job (a reusable-workflow call)
// succeeds with the given outputs, then every other job runs only if all jobs
// it needs succeeded (the implicit success()) and its own `if` holds. The
// decision job and the deploy job's validation step execute their real
// scripts; the build job is assumed to succeed with a verified digest.
func runGraph(t *testing.T, ref string, releaseOut map[string]string, buildDigest string) map[string]string {
	t.Helper()
	jobs := loadReleaseWorkflow(t)
	outputs := map[string]string{}
	for k, v := range releaseOut {
		outputs["release."+k] = v
	}
	result := map[string]string{"release": "success"}
	order := []string{"release-decision", "build", "deploy"}
	for _, name := range order {
		job := jobs[name]
		runs := true
		for _, n := range needsList(job) {
			if result[n] != "success" {
				runs = false
			}
		}
		if runs && !evalIf(t, job.If, ref, outputs) {
			runs = false
		}
		if !runs {
			result[name] = "skipped"
			continue
		}
		result[name] = "success"
		switch name {
		case "release-decision":
			if res := runStepScript(t, job.Steps[0], outputs); res.exitCode != 0 {
				result[name] = "failure"
			}
		case "build":
			outputs["build.digest"] = buildDigest
		case "deploy":
			if res := runStepScript(t, job.Steps[0], outputs); res.exitCode != 0 {
				result[name] = "failure"
			}
		}
	}
	return result
}

// BR-022 AC-3, AC-4, AC-9: build and deploy run only after a successful
// release decision. `released == 'true'` in an `if` is case-insensitive, so a
// decision of `True` would pass it; the decision job rejects it and, because
// build needs that job, build and deploy do not run.
func TestReleaseWorkflow_FailedReleaseDecisionStopsBuildAndDeploy(t *testing.T) {
	good := map[string]string{"released": "true", "tag": goodTag}
	with := func(released, tag string) map[string]string {
		return map[string]string{"released": released, "tag": tag}
	}
	const ok, fail, skip = "success", "failure", "skipped"
	cases := []struct {
		name                    string
		ref                     string
		out                     map[string]string
		decision, build, deploy string
	}{
		{"main, release", "refs/heads/main", good, ok, ok, ok},
		{"master dispatch, release", "refs/heads/master", good, ok, ok, ok},
		{"main, exact false is a successful no-release run", "refs/heads/main", with("false", "v4.9.6"), ok, skip, skip},
		{"master, exact false", "refs/heads/master", with("false", ""), ok, skip, skip},
		// The reviewer's case: otherwise valid tag and outputs, invalid decision.
		{"main, True", "refs/heads/main", with("True", goodTag), fail, skip, skip},
		{"main, TRUE", "refs/heads/main", with("TRUE", goodTag), fail, skip, skip},
		{"master, True", "refs/heads/master", with("True", goodTag), fail, skip, skip},
		{"main, false with another case", "refs/heads/main", with("False", goodTag), fail, skip, skip},
		{"main, decision missing", "refs/heads/main", with("", goodTag), fail, skip, skip},
		{"main, unrecognised decision", "refs/heads/main", with("yes", goodTag), fail, skip, skip},
		{"main, true with a padded value", "refs/heads/main", with("true ", goodTag), fail, skip, skip},
		{"main, true without a tag", "refs/heads/main", with("true", ""), fail, skip, skip},
		{"main, true with a malformed tag", "refs/heads/main", with("true", "4.13.0"), fail, skip, skip},
		// Other refs: the pinned release job is skipped (empty outputs) and so
		// is everything after it, exactly as before.
		{"dispatch from a feature branch", "refs/heads/feature/x", with("", ""), skip, skip, skip},
		{"dispatch from a tag ref", "refs/tags/v1.0.0", with("", ""), skip, skip, skip},
		{"feature branch, even with a stray true", "refs/heads/feature/x", good, skip, skip, skip},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := runGraph(t, c.ref, c.out, goodDigest)
			if got["release-decision"] != c.decision || got["build"] != c.build || got["deploy"] != c.deploy {
				t.Errorf("results = decision %s, build %s, deploy %s; want %s, %s, %s",
					got["release-decision"], got["build"], got["deploy"], c.decision, c.build, c.deploy)
			}
		})
	}

	// The first deploy step still guards the digest when the decision is valid.
	t.Run("valid decision, build delivered no digest", func(t *testing.T) {
		got := runGraph(t, "refs/heads/main", good, "")
		if got["build"] != ok || got["deploy"] != fail {
			t.Errorf("results = build %s, deploy %s; want build success, deploy failure at the first step", got["build"], got["deploy"])
		}
	})
}
