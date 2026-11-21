package worker

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
)

// rtspsMediaReportEnv names the per-attempt file a supported ffmpeg build
// writes its encrypted-RTSP UDP media evidence to. The SETUP response travels
// inside TLS, so the worker cannot read the media destination or the send
// result itself; a build that honours `-rtsp_transport udp` for rtsps must
// report both at the send site. Each line is one send attempt:
//
//	{"family":"rtp","target":"192.0.2.10:5004","result":"sent"}
//	{"family":"rtcp","target":"192.0.2.10:5005","result":"failed"}
//
// `target` is the actual destination the build used, `family` is rtp or rtcp,
// and `result` is sent or failed. The worker records these as derived,
// server-origin datagram flows (C-134, C-139, C-142).
const rtspsMediaReportEnv = "RFFMPEG_RTSPS_MEDIA_REPORT"

// rtspsMediaReport is the evidence channel of one supported-build attempt.
type rtspsMediaReport struct {
	path string
}

// newRTSPSMediaReport reserves a job-private path for one attempt. The file
// itself is left to the build: its absence means the build reported nothing.
func newRTSPSMediaReport(dir string) (*rtspsMediaReport, error) {
	file, err := os.CreateTemp(dir, ".rtsps-media-*.jsonl")
	if err != nil {
		return nil, fmt.Errorf("reserve RTSPS media report: %w", err)
	}
	path := file.Name()
	if err := file.Close(); err != nil {
		_ = os.Remove(path)
		return nil, fmt.Errorf("reserve RTSPS media report: %w", err)
	}
	if err := os.Remove(path); err != nil {
		return nil, fmt.Errorf("reserve RTSPS media report: %w", err)
	}
	return &rtspsMediaReport{path: path}, nil
}

func (r *rtspsMediaReport) env() string {
	return rtspsMediaReportEnv + "=" + r.path
}

func (r *rtspsMediaReport) remove() {
	_ = os.Remove(r.path)
}

// collect reads and validates the build's report. A missing file is an empty
// report: the caller decides whether a successful execution without evidence
// is acceptable (it is not for a supported explicit-UDP rtsps request).
func (r *rtspsMediaReport) collect() ([]pushDatagramFlow, error) {
	data, err := os.ReadFile(r.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read RTSPS media report: %w", err)
	}
	return parseRTSPSMediaReport(data)
}

type rtspsMediaRecord struct {
	Family string `json:"family"`
	Target string `json:"target"`
	Result string `json:"result"`
}

// parseRTSPSMediaReport turns the build's JSON lines into one flow per
// destination. Repeated sends to one destination are one flow. C-142 makes any
// local send failure report `failed`, so a failing line wins whatever its
// order; the separate send fact carried alongside records that media did leave
// the host, which is what forbids switching away after delivery (C-137). A
// malformed line is an error rather than a silently dropped record, because a
// missing element must not pass as a complete connection list.
func parseRTSPSMediaReport(data []byte) ([]pushDatagramFlow, error) {
	var flows []pushDatagramFlow
	index := make(map[string]int)
	for lineNumber, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var record rtspsMediaRecord
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			return nil, fmt.Errorf("RTSPS media report line %d: %w", lineNumber+1, err)
		}
		family := strings.ToLower(strings.TrimSpace(record.Family))
		if family != "rtp" && family != "rtcp" {
			return nil, fmt.Errorf("RTSPS media report line %d: family %q is not rtp or rtcp", lineNumber+1, record.Family)
		}
		result := strings.ToLower(strings.TrimSpace(record.Result))
		if result != pushResultSent && result != pushResultFailed {
			return nil, fmt.Errorf("RTSPS media report line %d: result %q is not sent or failed", lineNumber+1, record.Result)
		}
		target, err := normalizeMediaTarget(record.Target)
		if err != nil {
			return nil, fmt.Errorf("RTSPS media report line %d: %w", lineNumber+1, err)
		}
		key := family + " " + target
		if at, ok := index[key]; ok {
			if result == pushResultSent {
				flows[at].Sent = true
			} else {
				flows[at].Result = pushResultFailed
			}
			continue
		}
		index[key] = len(flows)
		flows = append(flows, pushDatagramFlow{
			Family:  family,
			Purpose: "derived",
			Target:  target,
			Origin:  pushOriginServer,
			Result:  result,
			Sent:    result == pushResultSent,
		})
	}
	return flows, nil
}

// normalizeMediaTarget accepts only an address:port, because C-134 records the
// actual destination rather than a name the build resolved later.
func normalizeMediaTarget(raw string) (string, error) {
	host, portText, err := net.SplitHostPort(strings.TrimSpace(raw))
	if err != nil {
		return "", fmt.Errorf("target %q is not address:port", raw)
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return "", fmt.Errorf("target %q does not name a literal address", raw)
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		return "", fmt.Errorf("target %q has an invalid port", raw)
	}
	return net.JoinHostPort(addr.String(), strconv.Itoa(port)), nil
}
