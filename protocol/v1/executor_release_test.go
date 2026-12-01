package protocol

import "testing"

func TestExecutorReleaseBoundaries(t *testing.T) {
	units := map[string][]byte{}
	for _, name := range ExecutorUnitNames() {
		units[name] = []byte("signed unit")
	}
	if err := validateExecutorUnits(ExecutorTool, units); err != nil {
		t.Fatal(err)
	}
	if err := validateExecutorUnits("business-tool", units); err == nil {
		t.Fatal("business release accepted systemd files")
	}
	if _, err := (ToolPublisher{Tool: ExecutorTool}).Verify(Bundle{}); err == nil || err.Error() != "平台组件不能使用工具发布密钥" {
		t.Fatal("repository publisher did not reject the reserved executor identity", err)
	}
	const worker = "pto-executor.service"
	delete(units, worker)
	if err := validateExecutorUnits(ExecutorTool, units); err == nil {
		t.Fatal("accepted incomplete worker package")
	}
	for _, path := range []string{"pto-executor-update.service", "../pto-executor.service", "/etc/systemd/system/other.service"} {
		units[path] = []byte("replacement")
		if err := validateExecutorUnits(ExecutorTool, units); err == nil {
			t.Fatal("accepted replacement outside the worker files", path)
		}
		delete(units, path)
	}
	units[worker] = make([]byte, MaxExecutorUnit+1)
	if err := validateExecutorUnits(ExecutorTool, units); err == nil {
		t.Fatal("accepted oversized worker unit")
	}
}
