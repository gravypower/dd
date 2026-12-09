package api

import (
	"encoding/json"
	"testing"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
)

type capturedPublication struct {
	topic    string
	qos      byte
	retained bool
	payload  interface{}
}

// The retained map models what a newly subscribed HA instance receives.
type recordingMQTTClient struct {
	mqtt.Client
	sent     []capturedPublication
	retained map[string]interface{}
}

func (c *recordingMQTTClient) IsConnected() bool { return true }
func (c *recordingMQTTClient) Publish(topic string, qos byte, retain bool, payload interface{}) mqtt.Token {
	c.sent = append(c.sent, capturedPublication{topic, qos, retain, payload})
	if retain {
		if c.retained == nil {
			c.retained = make(map[string]interface{})
		}
		c.retained[topic] = payload
	}
	return completedPublishToken{}
}

type completedPublishToken struct{}

func (completedPublishToken) Wait() bool                     { return true }
func (completedPublishToken) WaitTimeout(time.Duration) bool { return true }
func (completedPublishToken) Error() error                   { return nil }
func (completedPublishToken) Done() <-chan struct{} {
	done := make(chan struct{})
	close(done)
	return done
}

func TestHAReplayReceivesLastPublishedState(t *testing.T) {
	for _, state := range []string{"closed", "open", "opening", "closing", "stopped"} {
		t.Run(state, func(t *testing.T) {
			client := &recordingMQTTClient{}
			handler := NewMQTTHandler(client, logger)
			if err := handler.PublishStatus("dd-door", "test", state); err != nil {
				t.Fatal(err)
			}
			if got := client.retained["dd-door/test/state"]; got != state {
				t.Fatalf("HA restart receives state %v; want retained %q", got, state)
			}
			if client.sent[0].qos != 1 {
				t.Fatal("state must use acknowledged delivery")
			}
		})
	}
}

func TestHAReplayReceivesPosition(t *testing.T) {
	client := &recordingMQTTClient{}
	handler := NewMQTTHandler(client, logger)
	if err := handler.PublishPosition("dd-door", "test", 0); err != nil {
		t.Fatal(err)
	}
	if got := client.retained["dd-door/test/position"]; got != "0" {
		t.Fatalf("HA restart receives position %v; want retained zero", got)
	}
	if client.sent[0].qos != 1 {
		t.Fatal("position must use acknowledged delivery")
	}
}

func TestFreshUnchangedReadingRepairsMissingMQTTState(t *testing.T) {
	for _, observation := range []struct {
		state    string
		position int
	}{{"closed", 0}, {"open", 100}} {
		t.Run(observation.state, func(t *testing.T) {
			client := &recordingMQTTClient{}
			handler := NewMQTTHandler(client, logger)
			for i := 0; i < 2; i++ {
				// A broker restart without retained persistence loses its saved state.
				client.retained = nil
				if err := handler.RepublishFinalState("dd-door", "test", observation.state, observation.position); err != nil {
					t.Fatal(err)
				}
				if got := client.retained["dd-door/test/state"]; got != observation.state {
					t.Fatalf("missing recovered state: %v", got)
				}
				if got := client.retained["dd-door/test/availability"]; got != "online" {
					t.Fatalf("missing recovered availability: %v", got)
				}
			}
			for _, publication := range client.sent {
				if publication.topic != "dd-door/test/state" && publication.topic != "dd-door/test/availability" {
					t.Fatalf("observation published an unexpected topic: %s", publication.topic)
				}
			}
		})
	}
}

func TestFinalStateRefreshRejectsUnconfirmedReadings(t *testing.T) {
	for _, observation := range []struct {
		state    string
		position int
	}{
		{"closed", 100}, {"open", 0}, {"closed", 50}, {"opening", 0}, {"closing", 100}, {"unknown", 0},
	} {
		client := &recordingMQTTClient{}
		handler := NewMQTTHandler(client, logger)
		if err := handler.RepublishFinalState("dd-door", "test", observation.state, observation.position); err == nil {
			t.Fatal("accepted unconfirmed state")
		}
		if len(client.sent) != 0 {
			t.Fatal("unconfirmed reading published a state")
		}
	}
}

func TestDiscoveryKeepsCommandsNonRetainedAndRequiresBridgeHealth(t *testing.T) {
	client := &recordingMQTTClient{}
	handler := NewMQTTHandler(client, logger)
	ConfigureDevice(handler, nil, "dd-door", DoorStatusDevice{ID: "discovery-test", Name: "Garage"}, BasicInfo{})
	payload, ok := client.retained["homeassistant/cover/discovery-test/config"].([]byte)
	if !ok {
		t.Fatal("discovery was not retained")
	}
	var config map[string]interface{}
	if err := json.Unmarshal(payload, &config); err != nil {
		t.Fatal(err)
	}
	if config["retain"] != false {
		t.Fatal("door commands must never be retained")
	}
	if config["availability_mode"] != "all" {
		t.Fatal("door and bridge availability must both be required")
	}
	if config["unique_id"] != "cover_discovery-test" {
		t.Fatal("entity identity changed")
	}
}
