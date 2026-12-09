package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
	"github.com/gravypower/dd"
	ddapi "github.com/gravypower/dd/api"
	"github.com/gravypower/dd/helper"
	"github.com/sirupsen/logrus"
)

// Door position constants (0-100 scale)
const (
	// CLOSE represents a fully closed door position
	CLOSE = 0
	// OPEN represents a fully open door position
	OPEN = 100
)

// transitionGrace is how long a door may sit in "opening"/"closing" while still
// reporting the opposite end position before we accept that the move never happened.
const transitionGrace = 90 * time.Second

// Reconnect backoff bounds for a lost device session.
const (
	reconnectMinDelay = 5 * time.Second
	reconnectMaxDelay = 60 * time.Second
)

// Logger setup
var logger = logrus.New()

// Flags
var (
	flagCredentialsPath = flag.String("credentials", "dd-credentials.json", "path to credentials file")
	flagHost            = flag.String("host", "", "host to connect to")
	flagMqtt            = flag.String("mqtt", "", "mqtt server")
	flagMqttPort        = flag.Int("mqttPort", 1883, "mqtt port")
	flagMqttUser        = flag.String("mqttUser", "", "mqtt user")
	flagMqttPassword    = flag.String("mqttPassword", "", "mqtt password")
	flagMqttPrefix      = flag.String("mqttPrefix", "dd-door", "prefix for mqtt")
	flagRemoveEntity    = flag.String("removeEntity", "", "entity to remove from haus")
	flagDebug           = flag.Bool("debug", false, "debug mode")
	flagMetricsPort     = flag.Int("metricsPort", 9090, "port to expose Prometheus metrics (0 to disable)")
	flagPollInterval    = flag.Duration("pollInterval", 60*time.Second, "polling interval for actual door status (0 to disable)")
)

func init() {
	logger.SetOutput(os.Stdout)
	logger.SetFormatter(&logrus.TextFormatter{
		FullTimestamp: true,
		ForceColors:   true,
	})
	logger.SetLevel(logrus.InfoLevel)
}

func main() {
	flag.Parse()

	credentials, err := helper.LoadCreds(*flagCredentialsPath)
	if err != nil {
		logger.WithField("*flagCredentialsPath", *flagCredentialsPath).WithError(err).Fatal("can't open credentials file")
	}

	// Optional Prometheus metrics server
	if *flagMetricsPort > 0 {
		ddapi.StartMetricsServer(*flagMetricsPort)
	}

	// MQTT connection setup
	mqttClient := connectToMQTT(*flagMqtt, *flagMqttUser, *flagMqttPassword, *flagMqttPort)
	mqttHandler := ddapi.NewMQTTHandler(mqttClient, logger)

	// Wait for MQTT to be available before proceeding to init state machine (bounded)
	maxWait := 60 * time.Second
	deadline := time.Now().Add(maxWait)
	for !mqttClient.IsConnected() {
		if time.Now().After(deadline) {
			logger.Error("MQTT did not connect within 60s. Check broker address, port, and credentials (username/password). Exiting.")
			os.Exit(1)
		}
		logger.Warn("MQTT not available yet; waiting before initializing state machine...")
		time.Sleep(5 * time.Second)
	}
	logger.Info("MQTT is connected; proceeding with initialization")

	if *flagRemoveEntity != "" {
		err := mqttHandler.RemoveEntity(*flagRemoveEntity)
		if err != nil {
			logger.WithField("*flagRemoveEntity", *flagRemoveEntity).WithError(err).Fatal("can't remove entity")
		}
		return
	}

	ddConn := dd.Conn{Host: *flagHost, Debug: *flagDebug}
	err = ddConn.Connect(credentials.Credential)
	if err != nil {
		logger.WithError(err).Fatal("failed to connect to dd")
	}

	basicInfo, err := ddapi.FetchBasicInfo(&ddConn)
	if err != nil {
		logger.WithError(err).Fatal("failed to fetch basic device info")
	}
	logger.WithField("basicInfo", basicInfo).Debug("Fetched basic information about the connection")

	// Context for background goroutines
	ctx, cancel := context.WithCancel(context.Background())

	stopCh := make(chan os.Signal, 1)
	signal.Notify(stopCh, os.Interrupt, syscall.SIGTERM)

	// Wait for the termination signal
	go func() {
		<-stopCh
		logger.Info("Termination signal received")
		// Ensure resources are cleaned up
		logger.Info("Shutting down gracefully")
		// Cancel the background status loop first
		cancel()
		// Use thread-safe helper to get all devices
		allDevices := ddapi.GetAllDeviceFSMs()
		for deviceID, fsm := range allDevices {
			logger.Infof("Shutting down device: %s", deviceID)
			err := fsm.Trigger(context.Background(), "go_offline")
			if err != nil {
				logger.WithField("deviceID", deviceID).WithError(err).Error("Failed to set device to offline")
			} else {
				logger.WithField("deviceID", deviceID).Info("Device successfully set to offline")
			}
		}
		// A clean disconnect doesn't fire the last will, so say goodbye explicitly.
		if err := mqttHandler.PublishBridgeAvailability(*flagMqttPrefix, "offline"); err != nil {
			logger.WithError(err).Warn("Failed to publish bridge offline status")
		}
		mqttClient.Disconnect(250)
		os.Exit(0)
	}()

	statusCh := make(chan ddapi.DoorStatus)
	go handleStatusUpdates(ctx, &ddConn, credentials.Credential, statusCh)

	for status := range statusCh {
		for _, device := range status.Devices {
			logger.WithField("Position", device.Device.Position).Info("Announcing Position")

			// Ensure thread-safe access to DeviceFSMs using helper functions
			deviceFSM, exists := ddapi.GetDeviceFSM(device.ID)
			if !exists {
				deviceFSM = ddapi.ConfigureDevice(mqttHandler, &ddConn, *flagMqttPrefix, device, *basicInfo)
				// Subscriptions are handled in MQTT OnConnect handler
				logger.Info("Waiting on status updates...")
				err := deviceFSM.Trigger(context.Background(), "go_online")
				if err != nil {
					logger.WithError(err).Error("Failed to process 'go_online' event")
				}
			} else {
				logger.WithField("deviceID", device.ID).Info("Device already configured")
			}

			// Always publish position updates from the device
			err := mqttHandler.PublishPosition(*flagMqttPrefix, device.ID, device.Device.Position)
			if err != nil {
				logger.WithError(err).WithField("deviceID", device.ID).Error("Failed to publish position update")
			}
			
			// Update Prometheus metrics
			ddapi.UpdateDevicePositionMetric(device.ID, device.Device.Position)

			// Determine the desired FSM state based on position
			var haState string
			switch device.Device.Position {
			case OPEN:
				haState = "go_opened"
			case CLOSE:
				haState = "go_closed"
			default:
				// Intermediate position - we've already published the position above
				logger.WithFields(logrus.Fields{
					"Position": device.Device.Position,
					"deviceID": device.ID,
				}).Debug("Device at intermediate position")
				// A stop we requested has taken effect: the door is resting part-way.
				if deviceFSM.Current() == "stopping" {
					if err := deviceFSM.Trigger(context.Background(), "go_stopped"); err != nil {
						logger.WithError(err).WithField("deviceID", device.ID).Error("Failed to process 'go_stopped' event")
					}
				}
				continue // Otherwise don't trigger FSM for intermediate positions
			}

			currentState := deviceFSM.Current()
			// Refresh HA even when the observed end position has not changed.
			// Re-entering the FSM is unnecessary and could run command callbacks.
			if (currentState == "closed" && haState == "go_closed") ||
				(currentState == "open" && haState == "go_opened") {
				if err := mqttHandler.RepublishFinalState(*flagMqttPrefix, device.ID, currentState, device.Device.Position); err != nil {
					logger.WithError(err).WithField("deviceID", device.ID).Error("Failed to refresh unchanged device state")
				}
				continue
			}

			// Just after a command the door still reports its old end position, so ignore
			// that for a while. If it persists, the move never happened (e.g. the command
			// failed), and the reported position wins so the state can't stay stuck.
			if ((currentState == "opening" && haState == "go_closed") ||
				(currentState == "closing" && haState == "go_opened")) &&
				deviceFSM.StateAge() < transitionGrace {
				logger.WithFields(logrus.Fields{
					"currentState": currentState,
					"haState":      haState,
					"deviceID":     device.ID,
				}).Debug("Ignoring invalid state transition while opening or closing")
				continue
			}

			// Process the state transition
			err = deviceFSM.Trigger(context.Background(), haState)
			if err != nil {
				logger.WithError(err).
					WithField("haState", haState).
					WithField("currentState", deviceFSM.Current()).
					Error("Failed to process event")
			}
		}
	}

}

// Connect to MQTT broker
func connectToMQTT(broker, user, password string, port int) mqtt.Client {
	opts := mqtt.NewClientOptions()
	opts.AddBroker(fmt.Sprintf("tcp://%s:%d", broker, port))
	// Use a stable client ID for a persistent session
	opts.SetClientID("dd_haus")

	// Networking and timeouts
	opts.SetConnectTimeout(5 * time.Second)
	opts.SetWriteTimeout(5 * time.Second)

	// Make MQTT connection resilient
	opts.SetAutoReconnect(true)
	opts.SetConnectRetry(true)
	opts.SetConnectRetryInterval(5 * time.Second)
	// Enable persistent session and automatic resubscription
	opts.SetCleanSession(false)
	opts.SetResumeSubs(true)
	// Last will: if we die without a clean disconnect, the broker marks the bridge
	// (and so every door) unavailable in Home Assistant.
	bridgeTopic := ddapi.BridgeAvailabilityTopic(*flagMqttPrefix)
	opts.SetWill(bridgeTopic, "offline", 1, true)
	opts.SetOnConnectHandler(func(c mqtt.Client) {
		logger.Info("Connected to MQTT broker")
		// Not waited on: blocking inside this callback can stall the client.
		c.Publish(bridgeTopic, 1, true, "online")
		// Subscribe (or resubscribe) on every (re)connect
		subscribeToMQTTCommandTopics(ddapi.NewMQTTHandler(c, logger), *flagMqttPrefix)
	})
	opts.SetConnectionLostHandler(func(c mqtt.Client, err error) {
		logger.WithError(err).Warn("MQTT connection lost; will retry")
	})

	if user != "" {
		opts.SetUsername(user)
	}

	if password != "" {
		opts.SetPassword(password)
	}

	client := mqtt.NewClient(opts)
	if token := client.Connect(); !token.WaitTimeout(3 * time.Second) {
		logger.Warn("Initial MQTT connect timed out; auto-reconnect will continue in background")
	} else if err := token.Error(); err != nil {
		// Detect common authentication/authorization failures and fail fast
		errStr := strings.ToLower(err.Error())
		if strings.Contains(errStr, "not authorized") || strings.Contains(errStr, "not authorised") || strings.Contains(errStr, "bad user name or password") || strings.Contains(errStr, "unauthor") {
			logger.WithError(err).Error("MQTT authentication failed. Check username/password and broker ACLs.")
			os.Exit(1)
		}
		logger.WithError(err).Warn("Initial MQTT connect failed; will keep retrying in background")
	}

	return client
}

// Subscribe to MQTT topics
func subscribeToMQTTCommandTopics(mqttHandler *ddapi.MQTTHandler, prefix string) {
	commandTopics := fmt.Sprintf(ddapi.CommandTopicTemplate, prefix, "+")
	setPositionTopics := fmt.Sprintf(ddapi.SetPositionTopicTemplate, prefix, "+")

	// If not connected, skip subscribing; OnConnect will invoke us again
	if !mqttHandler.Client.IsConnected() {
		logger.WithField("topic", commandTopics).Warn("Skipping subscribe: MQTT not connected")
		return
	}

	// Subscribe to command topic
	token := mqttHandler.Client.Subscribe(commandTopics, 0, func(client mqtt.Client, msg mqtt.Message) {
		payload := strings.ToUpper(string(msg.Payload()))
		logger.WithField("payload", payload).WithField("topic", msg.Topic()).Info("processing mqtt command")
		handleCommand(msg.Topic(), payload)
	})
	if !token.WaitTimeout(3 * time.Second) {
		logger.WithField("topic", commandTopics).Warn("Subscribe timed out; will retry on next reconnect")
		return
	}
	if err := token.Error(); err != nil {
		logger.WithError(err).WithField("topic", commandTopics).Warn("Subscribe failed; will retry on next reconnect")
		return
	}
	logger.WithField("commandTopics", commandTopics).Info("Subscribed to command topic")

	// Subscribe to set_position topic
	token = mqttHandler.Client.Subscribe(setPositionTopics, 0, func(client mqtt.Client, msg mqtt.Message) {
		payload := string(msg.Payload())
		logger.WithField("payload", payload).WithField("topic", msg.Topic()).Info("processing mqtt set_position")
		handleSetPosition(msg.Topic(), payload)
	})
	if !token.WaitTimeout(3 * time.Second) {
		logger.WithField("topic", setPositionTopics).Warn("Subscribe timed out; will retry on next reconnect")
		return
	}
	if err := token.Error(); err != nil {
		logger.WithError(err).WithField("topic", setPositionTopics).Warn("Subscribe failed; will retry on next reconnect")
		return
	}
	logger.WithField("setPositionTopics", setPositionTopics).Info("Subscribed to set_position topic")
}

// Handle incoming MQTT messages
func handleCommand(topic string, command string) {
	parts := strings.Split(topic, "/")
	if len(parts) < 3 {
		logger.WithField("topic", topic).Warn("Invalid topic format")
		return
	}

	deviceID := parts[1]
	// Use thread-safe helper to access DeviceFSMs
	deviceFSM, exists := ddapi.GetDeviceFSM(deviceID)

	if !exists {
		logger.WithField("device", deviceID).Error("Device does not exist")
		return
	}

	switch command {
	case "ONLINE":
		err := deviceFSM.Trigger(context.Background(), "go_online")
		if err != nil {
			logger.WithError(err).Error("Failed to process 'go_online' event")
		}
	case "OFFLINE":
		err := deviceFSM.Trigger(context.Background(), "go_offline")
		if err != nil {
			logger.WithError(err).Error("Failed to process 'go_offline' event")
		}
	case "GO_OPEN":
		err := deviceFSM.Trigger(context.Background(), "go_open")
		if err != nil {
			logger.WithError(err).Error("Failed to process 'open' event")
		}
	case "GO_CLOSE":
		err := deviceFSM.Trigger(context.Background(), "go_close")
		if err != nil {
			logger.WithError(err).Error("Failed to process 'close' event")
		}
	case "STOP":
		err := deviceFSM.Trigger(context.Background(), "go_stop")
		if err != nil {
			logger.WithError(err).Error("Failed to process 'stop' event")
		}
	default:
		logger.WithFields(logrus.Fields{
			"deviceID": deviceID,
			"command":  command}).Warn("Unknown command for device")
	}
}

// Handle set_position MQTT messages
func handleSetPosition(topic string, positionStr string) {
	parts := strings.Split(topic, "/")
	if len(parts) < 3 {
		logger.WithField("topic", topic).Warn("Invalid topic format for set_position")
		return
	}

	deviceID := parts[1]
	// Use thread-safe helper to access DeviceFSMs
	deviceFSM, exists := ddapi.GetDeviceFSM(deviceID)

	if !exists {
		logger.WithField("device", deviceID).Error("Device does not exist for set_position")
		return
	}

	// Parse position
	position, err := strconv.Atoi(positionStr)
	if err != nil {
		logger.WithFields(logrus.Fields{
			"deviceID": deviceID,
			"position": positionStr,
			"error":    err,
		}).Error("Invalid position value - must be 0-100")
		return
	}

	// Validate range
	if position < 0 || position > 100 {
		logger.WithFields(logrus.Fields{
			"deviceID": deviceID,
			"position": position,
		}).Warn("Position out of range - clamping to 0-100")
	}

	logger.WithFields(logrus.Fields{
		"deviceID": deviceID,
		"position": position,
	}).Info("Setting door position")

	// Get the appropriate command for this position
	cmd := ddapi.GetCommandForPosition(position)
	ddapi.RecordCommand(deviceID, fmt.Sprintf("%d", cmd))

	// Execute the command
	err = ddapi.SafeCommand(deviceFSM.Conn, deviceID, cmd)
	if err != nil {
		logger.WithFields(logrus.Fields{
			"deviceID": deviceID,
			"position": position,
			"command":  cmd,
			"error":    err,
		}).Error("Failed to execute position command")
		return
	}

	logger.WithFields(logrus.Fields{
		"deviceID": deviceID,
		"position": position,
		"command":  cmd,
	}).Info("Position command executed successfully")
}

// sendStatus delivers a status unless we're shutting down.
func sendStatus(ctx context.Context, statusCh chan<- ddapi.DoorStatus, status *ddapi.DoorStatus) {
	select {
	case statusCh <- *status:
	case <-ctx.Done():
	}
}

// triggerAll fires an event on every known device.
func triggerAll(event string) {
	for deviceID, fsm := range ddapi.GetAllDeviceFSMs() {
		if err := fsm.Trigger(context.Background(), event); err != nil {
			logger.WithError(err).WithField("deviceID", deviceID).Debugf("Could not process '%s' event", event)
		}
	}
}

func handleStatusUpdates(ctx context.Context, conn *dd.Conn, cred dd.Credential, statusCh chan ddapi.DoorStatus) {
	status, err := ddapi.SafeFetchStatus(conn)
	if err != nil {
		logger.WithError(err).Error("Failed to fetch initial status")
		// Continue even if initial fetch fails - messages loop may recover
	} else {
		sendStatus(ctx, statusCh, status)
	}

	// Periodically poll the actual door status to self-heal state desynchronization
	if *flagPollInterval > 0 {
		go func() {
			ticker := time.NewTicker(*flagPollInterval)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					logger.Debug("Polling door state periodically")
					status, err := ddapi.SafeFetchStatus(conn)
					if err != nil {
						logger.WithError(err).Error("Failed to poll door status")
					} else {
						sendStatus(ctx, statusCh, status)
					}
				}
			}
		}()
	}

	// Read messages until shutdown. If the session is lost (device rebooted, network
	// blip, session expired), reconnect with backoff instead of giving up.
	for {
		err := helper.LoopMessages(ctx, conn, statusCh)
		if err == nil || ctx.Err() != nil {
			return
		}
		logger.WithError(err).Error("Error reading messages - connection may be lost; reconnecting")

		delay := reconnectMinDelay
		markedOffline := false
		for {
			if err := conn.Connect(cred); err == nil {
				break
			} else {
				logger.WithError(err).WithField("retryIn", delay).Warn("Reconnect to dd failed")
			}
			if !markedOffline {
				// Tell Home Assistant the doors are unavailable while we can't reach them.
				triggerAll("go_offline")
				markedOffline = true
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(delay):
			}
			if delay *= 2; delay > reconnectMaxDelay {
				delay = reconnectMaxDelay
			}
		}
		logger.Info("Reconnected to dd")
		if markedOffline {
			triggerAll("go_online")
		}

		// Resynchronise door state straight away.
		if status, err := ddapi.SafeFetchStatus(conn); err != nil {
			logger.WithError(err).Error("Failed to fetch status after reconnect")
		} else {
			sendStatus(ctx, statusCh, status)
		}
	}
}

