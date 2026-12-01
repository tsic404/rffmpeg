package worker

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseRTSPSMediaReport(t *testing.T) {
	flows, err := parseRTSPSMediaReport([]byte(`
{"family":"rtp","target":"192.0.2.10:5004","result":"sent"}
{"family":"rtcp","target":"192.0.2.10:5005","result":"failed"}
{"family":"rtp","target":"192.0.2.10:5004","result":"failed"}
`))
	if err != nil {
		t.Fatalf("parse report: %v", err)
	}
	if len(flows) != 2 {
		t.Fatalf("flows = %+v, want one rtp and one rtcp flow", flows)
	}
	rtp, rtcp := flows[0], flows[1]
	if rtp.Family != "rtp" || rtp.Purpose != "derived" || rtp.Origin != pushOriginServer ||
		rtp.Result != pushResultFailed || !rtp.Sent || rtp.Target != "192.0.2.10:5004" {
		t.Fatalf("rtp flow = %+v, want derived/server/failed at the reported target with the send fact kept", rtp)
	}
	if rtcp.Family != "rtcp" || rtcp.Purpose != "derived" || rtcp.Origin != pushOriginServer ||
		rtcp.Result != pushResultFailed || rtcp.Target != "192.0.2.10:5005" {
		t.Fatalf("rtcp flow = %+v, want derived/server/failed at the reported target", rtcp)
	}
}

// TestParseRTSPSMediaReportFailedWinsInEitherOrder pins C-142: any local send
// failure on a flow reports `failed`, whatever the line order, while the flow
// still records that media did leave the host (which is what forbids switching
// addresses afterwards).
func TestParseRTSPSMediaReportFailedWinsInEitherOrder(t *testing.T) {
	cases := map[string]string{
		"failure_first": `{"family":"rtp","target":"192.0.2.10:5004","result":"failed"}
{"family":"rtp","target":"192.0.2.10:5004","result":"sent"}`,
		"failure_last": `{"family":"rtp","target":"192.0.2.10:5004","result":"sent"}
{"family":"rtp","target":"192.0.2.10:5004","result":"failed"}`,
	}
	for name, report := range cases {
		t.Run(name, func(t *testing.T) {
			flows, err := parseRTSPSMediaReport([]byte(report + "\n"))
			if err != nil {
				t.Fatalf("parse report: %v", err)
			}
			if len(flows) != 1 {
				t.Fatalf("flows = %+v, want one merged rtp flow", flows)
			}
			if flows[0].Result != pushResultFailed {
				t.Fatalf("flow result = %q, want failed: a local send failure outranks a success on the same flow", flows[0].Result)
			}
			if !flows[0].Sent {
				t.Fatalf("flow = %+v, want the send fact kept so the address cannot be switched after delivery", flows[0])
			}
		})
	}
}

func TestParseRTSPSMediaReportRejectsMalformedLines(t *testing.T) {
	cases := map[string]string{
		"unknown family": `{"family":"udp","target":"192.0.2.10:5004","result":"sent"}`,
		"unknown result": `{"family":"rtp","target":"192.0.2.10:5004","result":"connected"}`,
		"named host":     `{"family":"rtp","target":"stream.example.test:5004","result":"sent"}`,
		"missing port":   `{"family":"rtp","target":"192.0.2.10","result":"sent"}`,
		"bad json":       `{"family":`,
	}
	for name, line := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := parseRTSPSMediaReport([]byte(line + "\n")); err == nil {
				t.Fatalf("report %q was accepted, want an error", line)
			}
		})
	}
}

func TestRTSPSMediaReportMissingFileIsEmpty(t *testing.T) {
	report := &rtspsMediaReport{path: filepath.Join(t.TempDir(), "missing.jsonl")}
	flows, err := report.collect()
	if err != nil {
		t.Fatalf("collect missing report: %v", err)
	}
	if len(flows) != 0 {
		t.Fatalf("flows = %+v, want none for a missing report", flows)
	}
}

func TestRTSPSMediaReportReservesAJobPrivatePath(t *testing.T) {
	dir := t.TempDir()
	report, err := newRTSPSMediaReport(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(report.path, dir) {
		t.Fatalf("report path = %q, want a path inside the job directory %q", report.path, dir)
	}
	if _, err := os.Stat(report.path); !os.IsNotExist(err) {
		t.Fatalf("report path exists before the build writes it: %v", err)
	}
	if err := os.WriteFile(report.path, []byte(`{"family":"rtp","target":"192.0.2.10:5004","result":"sent"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	flows, err := report.collect()
	if err != nil || len(flows) != 1 {
		t.Fatalf("collect = %+v, %v; want one flow", flows, err)
	}
}

// TestUsableSinceTreatsFailedMediaAsUnusableUntilMediaWasSent pins C-137's
// third unusability condition and the "no retry after media was sent" rule:
// a connected session does not make an address usable when its datagram flow
// failed locally, but a successful flow does, even if another flow failed.
func TestUsableSinceTreatsFailedMediaAsUnusableUntilMediaWasSent(t *testing.T) {
	ledger := newPushLedger()
	ledger.recordSession(pushConnectionKind{family: "rtsps", purpose: "session"}, "192.0.2.10:322", true, true)
	if !ledger.usableSince(0) {
		t.Fatal("a connected session should make the address usable")
	}

	ledger.recordDatagrams([]pushDatagramFlow{{
		Family: "rtp", Purpose: "derived", Target: "192.0.2.20:5004",
		Origin: pushOriginServer, Result: pushResultFailed,
	}})
	if ledger.usableSince(0) {
		t.Fatal("a local media send failure must make the address unusable before any media was sent")
	}

	ledger.recordDatagrams([]pushDatagramFlow{{
		Family: "rtcp", Purpose: "derived", Target: "192.0.2.20:5005",
		Origin: pushOriginServer, Result: pushResultSent,
	}})
	if !ledger.usableSince(0) {
		t.Fatal("once media was sent, the address must stay usable: switching would deliver the same product twice")
	}
}

// TestUsableSinceKeepsAddressAfterDeliveredThenFailed pins the combination the
// report merge produces: one flow sent media and failed locally afterwards. The
// element stays `failed` (C-142) but the address must stay usable, because
// media was already delivered and switching would re-deliver it (C-137).
func TestUsableSinceKeepsAddressAfterDeliveredThenFailed(t *testing.T) {
	ledger := newPushLedger()
	ledger.recordSession(pushConnectionKind{family: "rtsps", purpose: "session"}, "192.0.2.10:322", true, true)
	ledger.recordDatagrams([]pushDatagramFlow{{
		Family: "rtp", Purpose: "derived", Target: "192.0.2.20:5004",
		Origin: pushOriginServer, Result: pushResultFailed, Sent: true,
	}})
	digest := ledger.digestSince(0)
	if !digest.Sent || !digest.Failed {
		t.Fatalf("digest = %+v, want both the delivery and the local failure recorded", digest)
	}
	if !ledger.usableSince(0) {
		t.Fatal("a flow that delivered media must keep its address usable even after a later local failure")
	}
}
