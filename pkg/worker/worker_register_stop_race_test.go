package worker

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tsic404/rffmpeg/pkg/protocol"
)

// TestConcurrentRegisterAndReregisterCapabilities drives registrations that
// carry capabilities against concurrent re-registrations replaying the stored
// ones. The race detector is the assertion: an unlocked caps read or write
// fails this test under -race.
func TestConcurrentRegisterAndReregisterCapabilities(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/workers/register" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"worker_id":"caps-race-worker"}`))
	}))
	defer srv.Close()

	w, err := New(Config{ServerURL: srv.URL})
	if err != nil {
		t.Fatalf("New() failed: %v", err)
	}

	const iterations = 50
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := range iterations {
			caps := protocol.WorkerCapabilities{
				GPUModel:      strings.Repeat("g", i),
				Encoders:      []string{"libx264", strings.Repeat("e", i)},
				FFmpegVersion: strings.Repeat("v", i),
			}
			if err := w.Register(caps); err != nil {
				t.Errorf("Register() failed: %v", err)
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		for range iterations {
			w.reregister()
		}
	}()
	wg.Wait()
}

// TestRegisterCountersReadDoesNotRaceWithJobCompletion keeps Register's
// firstRegistration decision consistent with the job-completion counters: both
// sides must go through w.mu.
func TestRegisterCountersReadDoesNotRaceWithJobCompletion(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/workers/register" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"worker_id":"counter-race-worker"}`))
	}))
	defer srv.Close()

	w, err := New(Config{ServerURL: srv.URL})
	if err != nil {
		t.Fatalf("New() failed: %v", err)
	}

	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			w.mu.Lock()
			w.totalJobsCompleted++
			w.mu.Unlock()
		}
	}()

	for range 20 {
		if err := w.Register(protocol.WorkerCapabilities{}); err != nil {
			t.Errorf("Register() failed: %v", err)
			break
		}
	}
	close(stop)
	wg.Wait()
}

// TestPollRejectsJobPastStopCheck pins the ordering between the poll loop's
// jobsWG.Add and Stop's close(stopCh)+Wait: once stopCh is closed, a pull that
// already passed its stopCh check must not register or start a job.
func TestPollRejectsJobPastStopCheck(t *testing.T) {
	pullServed := make(chan struct{}, 1)
	releaseJob := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/jobs"):
			select {
			case pullServed <- struct{}{}:
			default:
			}
			_, _ = w.Write([]byte(`{"jobs":[{"id":"raced-job","input_files":[],"args":["-f","lavfi","-i","testsrc=duration=0.1","-f","null","-"]}]}`))
		case strings.Contains(r.URL.Path, "raced-job"):
			// Hold any job request open so a started job keeps its activeJobs
			// entry until cleanup, keeping the assertion below deterministic.
			<-releaseJob
			_, _ = w.Write([]byte(`{}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(releaseJob) })

	w, err := New(Config{ServerURL: srv.URL})
	if err != nil {
		t.Fatalf("New() failed: %v", err)
	}

	// Hold mu across the poll's stopCh check so the close below lands after the
	// check but before pollAndProcess can register the job. Closing stopCh here
	// is exactly what Stop does inside the same critical section.
	w.mu.Lock()
	pollDone := make(chan struct{})
	go func() {
		w.pollAndProcess(context.Background())
		close(pollDone)
	}()

	select {
	case <-pullServed:
	case <-time.After(5 * time.Second):
		t.Fatal("pollAndProcess never pulled jobs")
	}
	// The pull response has been served; pollAndProcess needs w.mu next, so
	// after this window the goroutine is parked on either the stopCh check or
	// the mutex while the test still owns it.
	time.Sleep(50 * time.Millisecond)
	close(w.stopCh)
	w.mu.Unlock()

	select {
	case <-pollDone:
	case <-time.After(5 * time.Second):
		t.Fatal("pollAndProcess did not return after stopCh was closed")
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	if _, started := w.activeJobs["raced-job"]; started {
		t.Error("pollAndProcess registered a job after stopCh was closed")
	}
}

// TestStopWaitsForAdmittedJobCleanup pins the ordering between job admission
// and Stop: once pollAndProcess has admitted a job, Stop must not return
// until that job's cleanup has completed, even when Stop runs before the
// job's goroutine starts.
func TestStopWaitsForAdmittedJobCleanup(t *testing.T) {
	jobStarted := make(chan struct{}, 1)
	releaseJob := make(chan struct{})
	var releaseJobOnce sync.Once
	releaseAll := func() { releaseJobOnce.Do(func() { close(releaseJob) }) }

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/jobs"):
			_, _ = w.Write([]byte(`{"jobs":[{"id":"admitted-job","input_files":[],"args":["-f","lavfi","-i","testsrc=duration=0.1","-f","null","-"]}]}`))
		case strings.Contains(r.URL.Path, "admitted-job"):
			select {
			case jobStarted <- struct{}{}:
			default:
			}
			<-releaseJob
			_, _ = w.Write([]byte(`{}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(releaseAll)

	admitted := make(chan struct{})
	releaseAdmit := make(chan struct{})
	var admittedOnce, releaseAdmitOnce sync.Once
	releaseAdmitSignal := func() { releaseAdmitOnce.Do(func() { close(releaseAdmit) }) }
	t.Cleanup(releaseAdmitSignal)
	prevHook := pollJobAdmittedHook
	pollJobAdmittedHook = func() {
		admittedOnce.Do(func() { close(admitted) })
		<-releaseAdmit
	}
	t.Cleanup(func() { pollJobAdmittedHook = prevHook })

	w, err := New(Config{ServerURL: srv.URL})
	if err != nil {
		t.Fatalf("New() failed: %v", err)
	}

	pollDone := make(chan struct{})
	go func() {
		w.pollAndProcess(context.Background())
		close(pollDone)
	}()

	select {
	case <-admitted:
	case <-time.After(5 * time.Second):
		t.Fatal("pollAndProcess did not admit a job")
	}
	w.mu.Lock()
	_, recorded := w.activeJobs["admitted-job"]
	w.mu.Unlock()
	if !recorded {
		t.Fatal("job was not recorded in activeJobs before the start hook")
	}

	// Stop is invoked while the admitted job's goroutine has not started yet.
	// It must wait for that job's cleanup instead of returning once the poll
	// loop is parked in the hook.
	stopDone := make(chan struct{})
	go func() {
		w.Stop()
		close(stopDone)
	}()

	select {
	case <-stopDone:
		t.Fatal("Stop returned while an admitted job had not finished cleanup")
	case <-time.After(200 * time.Millisecond):
	}

	releaseAdmitSignal()
	select {
	case <-jobStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("admitted job never reported to the server")
	}

	select {
	case <-stopDone:
		t.Fatal("Stop returned while the admitted job was still in flight")
	case <-time.After(200 * time.Millisecond):
	}

	releaseAll()
	select {
	case <-stopDone:
	case <-time.After(10 * time.Second):
		t.Fatal("Stop did not return after the admitted job finished cleanup")
	}
	select {
	case <-pollDone:
	case <-time.After(5 * time.Second):
		t.Fatal("pollAndProcess did not return")
	}

	w.mu.Lock()
	_, stillActive := w.activeJobs["admitted-job"]
	w.mu.Unlock()
	if stillActive {
		t.Error("Stop returned before the admitted job was removed from activeJobs")
	}
}
