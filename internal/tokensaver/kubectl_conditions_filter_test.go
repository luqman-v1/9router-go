package tokensaver

import (
	"strings"
	"testing"
)

// kubectl describe output in the shape of a real pod dump (managedFields and
// timestamps already carried over): the failing conditions block, the crash
// signature and the warning events must survive byte-identical.
const kubectlDescribeFixture = "Name:         api-7d8\n" +
	"Namespace:    default\n" +
	"Priority:     0\n" +
	"Node:         node-3/10.0.0.5\n" +
	"Start Time:   Tue, 15 Dec 2026 09:00:01 +0800\n" +
	"Labels:       app=api\n" +
	"              tier=backend\n" +
	"Annotations:  kubectl.kubernetes.io/default-container: api\n" +
	"Status:       Running\n" +
	"IP:           10.244.0.12\n" +
	"Containers:\n" +
	"  api:\n" +
	"    Container ID:   containerd://abc123\n" +
	"    Image:          registry.example.com/api:1.4.2\n" +
	"    Image ID:       registry.example.com/api@sha256:deadbeef\n" +
	"    State:          Waiting\n" +
	"      Reason:       CrashLoopBackOff\n" +
	"    Last State:     Terminated\n" +
	"      Reason:       Error\n" +
	"      Exit Code:    137\n" +
	"    Ready:          False\n" +
	"    Restart Count:  5\n" +
	"    Environment:\n" +
	"      DB_HOST:      postgres.default.svc\n" +
	"Conditions:\n" +
	"  Type              Status\n" +
	"  Initialized       True \n" +
	"  Ready             False \n" +
	"  ContainersReady   False \n" +
	"  PodScheduled      True \n" +
	"Events:\n" +
	"  Type     Reason     Age   From               Message\n" +
	"  ----     ------     ----  ----               -------\n" +
	"  Normal   Scheduled  12m   default-scheduler  Successfully assigned default/api-7d8 to node-3\n" +
	"  Normal   Pulled     12m   kubelet            Container image \"registry.example.com/api:1.4.2\" already present on machine\n" +
	"  Warning  BackOff    11m   kubelet            Back-off restarting failed container api in pod api-7d8_default(abc)\n"

func TestKubectlFilterKeepsFailingConditions(t *testing.T) {
	got := rtkToolResult(t, "kubectl describe pod api-7d8", kubectlDescribeFixture)

	// The failing conditions, the crash signature and the payload events
	// survive byte-identical.
	for _, want := range []string{
		"  Ready             False ",
		"  ContainersReady   False ",
		"      Exit Code:    137",
		"    Restart Count:  5",
		"      Reason:       CrashLoopBackOff",
		"  Warning  BackOff    11m   kubelet            Back-off restarting failed container api in pod api-7d8_default(abc)",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("failing payload line was mangled or dropped:\nwant: %q\ngot:\n%s", want, got)
		}
	}
	for _, noise := range []string{"managedFields", "creationTimestamp", "resourceVersion", "Start Time:"} {
		if strings.Contains(got, noise) {
			t.Fatalf("noise survived: %q\ngot:\n%s", noise, got)
		}
	}
	if rtkBodyLineCount(got) >= rtkBodyLineCount(kubectlDescribeFixture) {
		t.Fatalf("the filter did not shrink the body: %d lines in, %d lines out",
			rtkBodyLineCount(kubectlDescribeFixture), rtkBodyLineCount(got))
	}
}

// Healthy pods drop out of a wide listing; the failing row stays verbatim.
func TestKubectlFilterWideListingKeepsFailingRow(t *testing.T) {
	in := "NAME       READY   STATUS             RESTARTS   AGE   NODE\n"
	for i := range 10 {
		in += "svc-" + itoa(i) + "      1/1     Running            0          2h    node-" + itoa(i%3+1) + "\n"
	}
	in += "web-2c4    0/1     CrashLoopBackOff   5          12m   node-3\n" +
		"db-9f1     1/1     Running            0          2h    node-4\n"
	got := rtkToolResult(t, "kubectl get pods -o wide", in)
	for _, want := range []string{
		"NAME       READY   STATUS             RESTARTS   AGE   NODE",
		"web-2c4    0/1     CrashLoopBackOff   5          12m   node-3",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("listing row was mangled:\nwant: %q\ngot:\n%s", want, got)
		}
	}
	if strings.Contains(got, "api-7d8") {
		t.Fatalf("healthy row survived:\n%s", got)
	}
}

// Structured output still bypasses every filter.
func TestKubectlFilterSkipsJSONOutput(t *testing.T) {
	in := "{\n  \"apiVersion\": \"v1\",\n  \"kind\": \"Pod\",\n  \"items\": [\n    { \"metadata\": { \"name\": \"api-7d8\" } }\n  ]\n}\n"
	got := rtkToolResult(t, "kubectl get pods -o json", in)
	if got != in {
		t.Fatalf("JSON output was rewritten.\ninput:\n%s\noutput:\n%s", in, got)
	}
}
