package unidash

// The kubernetes module's actions: "unidash kubernetes ACTION", with its arguments as ARG_<KEY>.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// kubeDo is an action: what it says it did, or why it couldn't. env reads its arguments (ARG_<KEY>).
type kubeDo func(ctx context.Context, k *kubeClient, env func(string) string) (string, error)

var kubeActions = map[string]kubeDo{
	"restart":    kubeRestart,
	"scale":      kubeScale,
	"delete-pod": kubeDeletePod,
	"cordon":     kubeCordon(true),
	"uncordon":   kubeCordon(false),
	"exec":       kubeExecAction,
	"shell":      kubeShellAction,
}

func kubeActionCmd(name string) {
	do := kubeActions[name]
	if do == nil {
		fmt.Fprintf(os.Stderr, "kubernetes: no action %q\n", name)
		os.Exit(2)
	}
	signal.Notify(make(chan os.Signal, 1), syscall.SIGPIPE)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	k, err := newKubeClient(os.Getenv("SETTING_KUBECONFIG"), os.Getenv("SETTING_CONTEXT"))
	if err == nil {
		var out string
		if out, err = do(ctx, k, os.Getenv); err == nil {
			if out != "" {
				fmt.Println(out)
			}
			return
		}
	}
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}

// kubeWorkloadPaths are the kinds of workload the actions take, and where they are in the API.
var kubeWorkloadPaths = map[string]string{"deployment": "deployments", "statefulset": "statefulsets", "daemonset": "daemonsets"}

// kubeWorkloadArg reads ARG_ID as kind/namespace/name, as the workloads table's keys are.
func kubeWorkloadArg(env func(string) string, kinds ...string) (kind, ns, name, path string, err error) {
	parts := strings.Split(env("ARG_ID"), "/")
	if len(parts) != 3 || parts[1] == "" || parts[2] == "" {
		return "", "", "", "", errors.New("which workload? give it as id, like deployment/default/web")
	}
	kind, ns, name = strings.ToLower(parts[0]), parts[1], parts[2]
	ok := false
	for _, k := range kinds {
		ok = ok || k == kind
	}
	if !ok {
		return "", "", "", "", fmt.Errorf("%s: only a %s", kind, strings.Join(kinds, " or a "))
	}
	return kind, ns, name, "/apis/apps/v1/namespaces/" + url.PathEscape(ns) + "/" + kubeWorkloadPaths[kind] + "/" + url.PathEscape(name), nil
}

// kubePodArg reads ARG_ID as namespace/name.
func kubePodArg(env func(string) string) (ns, name string, err error) {
	ns, name, ok := strings.Cut(env("ARG_ID"), "/")
	if !ok || ns == "" || name == "" || strings.Contains(name, "/") {
		return "", "", errors.New("which pod? give it as id, like default/web-5d9f7-abcde")
	}
	return ns, name, nil
}

// kubeRestart restarts a workload's pods as kubectl rollout restart does: a new annotation on its pod template, so its
// controller replaces them, one by one as its update strategy says.
func kubeRestart(ctx context.Context, k *kubeClient, env func(string) string) (string, error) {
	kind, ns, name, path, err := kubeWorkloadArg(env, "deployment", "statefulset", "daemonset")
	if err != nil {
		return "", err
	}
	patch := map[string]any{"spec": map[string]any{"template": map[string]any{"metadata": map[string]any{"annotations": map[string]string{
		"kubectl.kubernetes.io/restartedAt": time.Now().UTC().Format(time.RFC3339)}}}}}
	if err := k.call(ctx, "PATCH", path, "application/strategic-merge-patch+json", patch, nil); err != nil {
		return "", fmt.Errorf("%s %s/%s: %w", kind, ns, name, err)
	}
	return fmt.Sprintf("Restarting %s %s/%s: its pods are replaced as its update strategy says", kind, ns, name), nil
}

// kubeScale sets a deployment's or statefulset's replicas to ARG_REPLICAS: a number, or +1 or -1 for one more or less.
func kubeScale(ctx context.Context, k *kubeClient, env func(string) string) (string, error) {
	kind, ns, name, path, err := kubeWorkloadArg(env, "deployment", "statefulset")
	if err != nil {
		return "", err
	}
	arg := strings.TrimSpace(env("ARG_REPLICAS"))
	n, err := strconv.Atoi(arg)
	if err != nil {
		return "", errors.New("how many? give replicas as a number, or +1 or -1")
	}
	var cur struct{ Spec struct{ Replicas *int } }
	if err := k.call(ctx, "GET", path, "", nil, &cur); err != nil {
		return "", fmt.Errorf("%s %s/%s: %w", kind, ns, name, err)
	}
	was := 1
	if cur.Spec.Replicas != nil {
		was = *cur.Spec.Replicas
	}
	if arg[0] == '+' || arg[0] == '-' {
		n = was + n
	}
	if n < 0 || n > 1000 {
		return "", fmt.Errorf("%d replicas: it takes 0 to 1000", n)
	}
	if n == was {
		return fmt.Sprintf("%s %s/%s has %d replicas already", kind, ns, name, n), nil
	}
	if err := k.call(ctx, "PATCH", path+"/scale", "application/merge-patch+json", map[string]any{"spec": map[string]int{"replicas": n}}, nil); err != nil {
		return "", fmt.Errorf("%s %s/%s: %w", kind, ns, name, err)
	}
	return fmt.Sprintf("Scaled %s %s/%s to %d replicas (was %d)", kind, ns, name, n, was), nil
}

// kubeDeletePod deletes a pod, saying whether something makes it again.
func kubeDeletePod(ctx context.Context, k *kubeClient, env func(string) string) (string, error) {
	ns, name, err := kubePodArg(env)
	if err != nil {
		return "", err
	}
	path := "/api/v1/namespaces/" + url.PathEscape(ns) + "/pods/" + url.PathEscape(name)
	var p kPod
	if err := k.call(ctx, "GET", path, "", nil, &p); err != nil {
		return "", fmt.Errorf("pod %s/%s: %w", ns, name, err)
	}
	if err := k.call(ctx, "DELETE", path, "", nil, nil); err != nil {
		return "", fmt.Errorf("pod %s/%s: %w", ns, name, err)
	}
	if o := p.Metadata.OwnerReferences; len(o) > 0 {
		return fmt.Sprintf("Deleted pod %s/%s: its %s %s makes a new one", ns, name, strings.ToLower(o[0].Kind), kubeWorkloadOf(&p)), nil
	}
	return fmt.Sprintf("Deleted pod %s/%s: nothing owned it, so it doesn't come back", ns, name), nil
}

// kubeCordon marks a node unschedulable (cordon) or schedulable again: its pods stay where they are.
func kubeCordon(on bool) kubeDo {
	return func(ctx context.Context, k *kubeClient, env func(string) string) (string, error) {
		name := env("ARG_ID")
		if name == "" || strings.Contains(name, "/") {
			return "", errors.New("which node? give its name as id")
		}
		if err := k.call(ctx, "PATCH", "/api/v1/nodes/"+url.PathEscape(name), "application/merge-patch+json", map[string]any{"spec": map[string]bool{"unschedulable": on}}, nil); err != nil {
			return "", fmt.Errorf("node %s: %w", name, err)
		}
		if on {
			return "Cordoned " + name + ": no new pods go there; the ones on it stay", nil
		}
		return "Uncordoned " + name + ": new pods may go there again", nil
	}
}

// kubeExecTime is how long a command run with exec may take.
var kubeExecTime = 45 * time.Second

// kubeExecAction runs ARG_CMD with sh -c in pod ARG_ID (its container ARG_CONTAINER, else its first), and says what
// it printed and how it ended.
func kubeExecAction(ctx context.Context, k *kubeClient, env func(string) string) (string, error) {
	ns, name, err := kubePodArg(env)
	if err != nil {
		return "", err
	}
	cmd := env("ARG_CMD")
	if cmd == "" {
		return "", errors.New("what should it run? give the command as cmd")
	}
	ctx, cancel := context.WithTimeout(ctx, kubeExecTime)
	defer cancel()
	var out bytes.Buffer
	w := &cappedWriter{&out, 64 << 10}
	code, err := k.exec(ctx, ns, name, env("ARG_CONTAINER"), []string{"sh", "-c", cmd}, false, nil, w, w, nil)
	text := strings.TrimRight(out.String(), "\n")
	if out.Len() >= 64<<10 {
		text += "\n… (cut at 64 KB)"
	}
	if ctx.Err() == context.DeadlineExceeded {
		return text + fmt.Sprintf("\n… stopped waiting after %s", kubeExecTime), nil
	}
	if err != nil {
		return "", fmt.Errorf("pod %s/%s: %w", ns, name, err)
	}
	if code != 0 {
		return "", fmt.Errorf("%s\n(exit code %d)", text, code)
	}
	return text, nil
}

// kubeShellAction opens a shell in pod ARG_ID (its container ARG_CONTAINER), or runs ARG_CMD, on this process's
// terminal: the module's terminal action (terminal.go).
func kubeShellAction(ctx context.Context, k *kubeClient, env func(string) string) (string, error) {
	ns, name, err := kubePodArg(env)
	if err != nil {
		return "", err
	}
	script := "if command -v bash >/dev/null 2>&1; then exec bash; else exec sh; fi"
	if s := env("ARG_CMD"); s != "" {
		script = s
	}
	cmd := []string{"/bin/sh", "-c", "TERM=xterm-256color; export TERM; " + script}
	code, err := kubeShell(ctx, k, ns, name, env("ARG_CONTAINER"), cmd, os.Stdin, os.Stdout)
	if err != nil {
		return "", err
	}
	if code != 0 {
		os.Exit(code)
	}
	return "", nil
}

// kubeShell runs cmd in a pod with a TTY, through tty in raw mode, at its size and following it.
func kubeShell(ctx context.Context, k *kubeClient, ns, pod, container string, cmd []string, tty *os.File, out io.Writer) (int, error) {
	cols, rows, err := termSize(tty)
	if err != nil {
		return 0, errors.New("shell opens a terminal: open it from a dashboard")
	}
	restore, err := makeRaw(tty)
	if err != nil {
		return 0, err
	}
	defer restore()
	resize := make(chan [2]int, 4)
	resize <- [2]int{cols, rows}
	winch := make(chan os.Signal, 1)
	signal.Notify(winch, syscall.SIGWINCH)
	defer signal.Stop(winch)
	go func() {
		for range winch {
			if c, r, err := termSize(tty); err == nil {
				select {
				case resize <- [2]int{c, r}:
				default:
				}
			}
		}
	}()
	return k.exec(ctx, ns, pod, container, cmd, true, tty, out, out, resize)
}
