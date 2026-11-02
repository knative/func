//go:build e2e && !windows

package e2e

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/IBM/sarama"

	fn "knative.dev/func/pkg/functions"
)

// Tests of `func run` delivering records from Kafka (run.kafka) to a function
// with the Kafka runtime built into func. They need a Kafka broker reachable
// from this machine, without authentication, at the address given by
// FUNC_E2E_KAFKA_BROKERS (for example a single-node broker container listening
// on localhost:9092), and are skipped when it is not set. They run the function
// with the host builder, so need no cluster and no container engine.
//
//	FUNC_E2E_KAFKA_BROKERS=localhost:9092 make test-e2e-kafka-run

// KafkaBrokers is the broker address for the TestKafkaRun_ tests, read before
// the tests clear the environment (see setupEnv).
var KafkaBrokers = os.Getenv("FUNC_E2E_KAFKA_BROKERS")

// kafkaRunBrokers returns the broker address for the TestKafkaRun_ tests,
// skipping the test when none is given, once the broker answers.
func kafkaRunBrokers(t *testing.T) string {
	t.Helper()
	brokers := KafkaBrokers
	if brokers == "" {
		t.Skip("FUNC_E2E_KAFKA_BROKERS is not set")
	}
	// The broker may still be starting.
	deadline := time.Now().Add(2 * time.Minute)
	for {
		admin, err := sarama.NewClusterAdmin(strings.Split(brokers, ","), sarama.NewConfig())
		if err == nil {
			_ = admin.Close()
			return brokers
		}
		if time.Now().After(deadline) {
			t.Fatalf("Kafka broker %v is not reachable: %v", brokers, err)
		}
		time.Sleep(2 * time.Second)
	}
}

// TestKafkaRun_Delivery ensures `func run` delivers records from run.kafka to
// the function: the Kafka runtime started next to it (func re-executing itself
// as the runtime) consumes the topic and delivers each record to the function,
// which receives it intact, and commits the record's offset once the function
// has accepted it.
func TestKafkaRun_Delivery(t *testing.T) {
	brokers := kafkaRunBrokers(t)
	name := "func-e2e-test-kafka-run"
	root := fromCleanEnv(t, name)
	topic := fmt.Sprintf("func-e2e-kafka-run-%d", time.Now().UnixNano())
	group := topic + "-group"
	createKafkaTopic(t, brokers, topic)

	if err := newCmd(t, "init", "-l=go", "-t=cloudevents").Run(); err != nil {
		t.Fatal(err)
	}
	setKafkaConfig(t, root, &fn.KafkaConfig{Brokers: brokers, Topic: topic, ConsumerGroup: group})
	// Start the group at the topic's end (it is empty) with a committed
	// offset. A new group would look up the end only after the runtime
	// reports ready, and skip a record produced in between.
	commitKafkaOffset(t, brokers, group, topic, 0)

	run := startKafkaRun(t, newCmd(t, "run", "--builder=host", "--json"))
	run.waitForAddress(t)

	token := fmt.Sprintf("kafka-run-token-%d", time.Now().UnixNano())
	offset := produceKafkaRecord(t, brokers, topic, fmt.Sprintf(`{"token":%q}`, token))

	// The function (the cloudevents template) prints each event it receives.
	run.waitForOutput(t, token, time.Minute)
	waitForKafkaCommit(t, brokers, group, topic, offset+1)

	// Ctrl-C stops the run cleanly: func exits as interrupted, and the runtime
	// left the consumer group rather than being killed, which would keep it a
	// member until its session timed out.
	if err := run.interrupt(t); err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != 130 {
			t.Fatalf("func run did not exit as interrupted (status 0 or 130): %v", err)
		}
	}
	waitForKafkaGroupEmpty(t, brokers, group)
}

// TestKafkaRun_Killed ensures a `func run` killed outright, with no chance to
// stop the Kafka runtime it started, does not leave the runtime consuming: the
// runtime sees its stdin close and leaves the consumer group at once, rather
// than staying a member until its session times out.
func TestKafkaRun_Killed(t *testing.T) {
	brokers := kafkaRunBrokers(t)
	name := "func-e2e-test-kafka-run-killed"
	root := fromCleanEnv(t, name)
	topic := fmt.Sprintf("func-e2e-kafka-run-killed-%d", time.Now().UnixNano())
	group := topic + "-group"
	createKafkaTopic(t, brokers, topic)

	if err := newCmd(t, "init", "-l=go", "-t=cloudevents").Run(); err != nil {
		t.Fatal(err)
	}
	setKafkaConfig(t, root, &fn.KafkaConfig{Brokers: brokers, Topic: topic, ConsumerGroup: group})

	// Reported running once the runtime has joined the group.
	run := startKafkaRun(t, newCmd(t, "run", "--builder=host", "--json"))
	run.waitForAddress(t)

	// Kill func alone, not its process group: the runtime and the function
	// keep running. (Not waited for: the function still holds func's output,
	// and the group must be checked well within the session timeout.)
	if err := run.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	waitForKafkaGroupEmpty(t, brokers, group)
}

// TestKafkaRun_UnreachableBroker ensures `func run` fails, as soon as the
// Kafka runtime gives up on the broker, rather than running a function that
// would receive nothing.
func TestKafkaRun_UnreachableBroker(t *testing.T) {
	_ = kafkaRunBrokers(t) // runs along with the other TestKafkaRun_ tests
	name := "func-e2e-test-kafka-run-unreachable"
	root := fromCleanEnv(t, name)

	if err := newCmd(t, "init", "-l=go", "-t=cloudevents").Run(); err != nil {
		t.Fatal(err)
	}
	setKafkaConfig(t, root, &fn.KafkaConfig{Brokers: "127.0.0.1:1", Topic: "unreachable", ConsumerGroup: "unreachable"})

	run := startKafkaRun(t, newCmd(t, "run", "--builder=host"))
	select {
	case err := <-run.exited:
		if err == nil {
			t.Fatal("func run succeeded against an unreachable broker")
		}
	case <-time.After(5 * time.Minute):
		t.Fatalf("func run did not fail against an unreachable broker. output:\n%s", run.output())
	}
	// The runtime exited (it does not merely fail to become ready in time).
	if out := run.output(); !strings.Contains(out, "the Kafka runtime exited before becoming ready") {
		t.Fatalf("expected func run to report the runtime exiting. output:\n%s", out)
	}
}

// setKafkaConfig sets run.kafka of the function at root.
func setKafkaConfig(t *testing.T, root string, k *fn.KafkaConfig) {
	t.Helper()
	f, err := fn.NewFunction(root)
	if err != nil {
		t.Fatal(err)
	}
	f.Run.Kafka = k
	if err := f.Write(); err != nil {
		t.Fatal(err)
	}
}

func createKafkaTopic(t *testing.T, brokers, topic string) {
	t.Helper()
	admin, err := sarama.NewClusterAdmin(strings.Split(brokers, ","), sarama.NewConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	if err := admin.CreateTopic(topic, &sarama.TopicDetail{NumPartitions: 1, ReplicationFactor: 1}, false); err != nil {
		t.Fatal(err)
	}
}

// produceKafkaRecord produces a record to the topic's only partition and
// returns its offset.
func produceKafkaRecord(t *testing.T, brokers, topic, value string) int64 {
	t.Helper()
	config := sarama.NewConfig()
	config.Producer.Return.Successes = true
	producer, err := sarama.NewSyncProducer(strings.Split(brokers, ","), config)
	if err != nil {
		t.Fatal(err)
	}
	defer producer.Close()
	_, offset, err := producer.SendMessage(&sarama.ProducerMessage{Topic: topic, Value: sarama.StringEncoder(value)})
	if err != nil {
		t.Fatal(err)
	}
	return offset
}

// commitKafkaOffset commits offset (the offset of the next record to consume)
// for the group on the topic's only partition, as if the group had consumed
// up to there.
func commitKafkaOffset(t *testing.T, brokers, group, topic string, offset int64) {
	t.Helper()
	client, err := sarama.NewClient(strings.Split(brokers, ","), sarama.NewConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	offsets, err := sarama.NewOffsetManagerFromClient(group, client)
	if err != nil {
		t.Fatal(err)
	}
	defer offsets.Close()
	partition, err := offsets.ManagePartition(topic, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer partition.Close()
	partition.MarkOffset(offset, "")
	offsets.Commit()
	waitForKafkaCommit(t, brokers, group, topic, offset)
}

// waitForKafkaCommit waits for the group to commit offset (the offset of the
// next record to consume) on the topic's only partition.
func waitForKafkaCommit(t *testing.T, brokers, group, topic string, offset int64) {
	t.Helper()
	admin, err := sarama.NewClusterAdmin(strings.Split(brokers, ","), sarama.NewConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	var committed int64 = -1
	deadline := time.Now().Add(time.Minute)
	for time.Now().Before(deadline) {
		res, err := admin.ListConsumerGroupOffsets(group, map[string][]int32{topic: {0}})
		if err == nil {
			if block := res.GetBlock(topic, 0); block != nil {
				if committed = block.Offset; committed >= offset {
					return
				}
			}
		}
		time.Sleep(time.Second)
	}
	t.Fatalf("group %v committed offset %v on %v, want %v", group, committed, topic, offset)
}

// waitForKafkaGroupEmpty waits up to 6s for the group to have no members
// left: well within the members' session timeout (sarama's default of 10s,
// which the runtime keeps), so an empty group shows the members left it,
// rather than the broker expiring them.
func waitForKafkaGroupEmpty(t *testing.T, brokers, group string) {
	t.Helper()
	admin, err := sarama.NewClusterAdmin(strings.Split(brokers, ","), sarama.NewConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	state := ""
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		groups, err := admin.DescribeConsumerGroups([]string{group})
		if err == nil && len(groups) == 1 {
			if state = groups[0].State; state == "Empty" {
				return
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("group %v is %q, want Empty: a member did not leave the group", group, state)
}

// kafkaRun is a running `func run`, its output captured.
type kafkaRun struct {
	cmd     *exec.Cmd
	mu      sync.Mutex
	out     bytes.Buffer
	address chan string
	exited  chan error
}

// startKafkaRun starts cmd, capturing its output, in a process group of its
// own, as a shell runs a command, so interrupting the group interrupts func
// and the processes it starts as Ctrl-C does. It stops them when the test
// ends.
func startKafkaRun(t *testing.T, cmd *exec.Cmd) *kafkaRun {
	t.Helper()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	r := &kafkaRun{cmd: cmd, address: make(chan string, 1), exited: make(chan error, 1)}
	stdout, w := io.Pipe()
	cmd.Stdout = w
	cmd.Stderr = r
	go func() {
		s := bufio.NewScanner(stdout)
		for s.Scan() {
			line := s.Text()
			_, _ = r.Write([]byte(line + "\n"))
			var o struct {
				Address string `json:"address"`
			}
			if strings.HasPrefix(line, "{") && json.Unmarshal([]byte(line), &o) == nil && o.Address != "" {
				select {
				case r.address <- o.Address:
				default:
				}
			}
		}
	}()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		err := cmd.Wait()
		_ = w.Close()
		r.exited <- err
	}()
	t.Cleanup(func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) // whatever is left of the group
		t.Logf("func run output:\n%s", r.output())
	})
	return r
}

func (r *kafkaRun) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.out.Write(p)
}

func (r *kafkaRun) output() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.out.String()
}

// waitForAddress waits for func run to report the function running.
func (r *kafkaRun) waitForAddress(t *testing.T) string {
	t.Helper()
	select {
	case address := <-r.address:
		return address
	case err := <-r.exited:
		t.Fatalf("func run exited (%v) before the function was running. output:\n%s", err, r.output())
	case <-time.After(10 * time.Minute):
		t.Fatalf("func run did not report the function running. output:\n%s", r.output())
	}
	return ""
}

// waitForOutput waits for func run's output to contain s.
func (r *kafkaRun) waitForOutput(t *testing.T, s string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for !strings.Contains(r.output(), s) {
		if time.Now().After(deadline) {
			t.Fatalf("func run output does not contain %q. output:\n%s", s, r.output())
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// interrupt stops func run as Ctrl-C does, interrupting every process of its
// process group (func, the function and the Kafka runtime), and returns how
// func exited.
func (r *kafkaRun) interrupt(t *testing.T) error {
	t.Helper()
	if err := syscall.Kill(-r.cmd.Process.Pid, syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-r.exited:
		return err
	case <-time.After(time.Minute):
		t.Fatalf("func run did not stop on interrupt. output:\n%s", r.output())
	}
	return nil
}
