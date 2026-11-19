# Changelog

All notable changes to this add-on will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.0.0/).

## [0.3.6] - 2026-11-19

### Added
- Bridge availability topic (`<prefix>/bridge/availability`) with an MQTT last will, so
  doors show as unavailable in Home Assistant if the add-on crashes or loses power

### Fixed
- Every status message from the door was delivered (and published) twice
- An RPC reply could be dropped if another poll received it first, causing a 20s timeout
- Malformed or truncated encrypted payloads could crash the bridge
- Requests to an unresponsive door hung forever; they now time out after 30s
- A lost door session ended the bridge; it now reconnects with backoff and marks the
  doors unavailable in Home Assistant while disconnected
- A single undecodable message stopped all further status updates
- A door stuck in `opening`/`closing` (e.g. after a failed command) never recovered;
  the reported position now wins after 90s
- Stop now ends in the `stopped` state; the invalid `stopping` state is no longer
  published to Home Assistant
- armhf builds targeted ARMv7 and could not run on ARMv6 devices (Pi Zero/1)
- The session secret and registration password are no longer written to logs

## [0.3.5] - 2026-05-31

### Added
- `poll_interval` option to periodically poll the actual door status (default 60s)
- Prometheus metrics endpoint in the bridge
- Credentials file is now encrypted at rest; plaintext files are migrated automatically
- Configuration option names and descriptions in the add-on UI

### Fixed
- Credentials files starting with a UTF-8 byte order mark failed to load

## [0.3.4] - 2025-12-02

### Fixed
- Watchdog configuration actually removed from the add-on config

## [0.3.3] - 2025-12-02

### Fixed
- Removed incorrect watchdog configuration that was causing add-on to restart every ~4 minutes
- Watchdog was checking MQTT broker TCP port instead of add-on health (add-on is a client, not a server)

## [0.3.2] - 2025-12-02

### Fixed
- Removed MQTT section from schema validation to fix "Missing option 'mqtt?'" error
- MQTT configuration is now truly optional - add manually only if using custom broker
- Schema validation no longer blocks add-on installation when MQTT section is omitted

## [0.3.1] - 2025-12-02

### Changed
- Made MQTT configuration completely optional - now defaults to Home Assistant MQTT integration
- Removed requirement to specify MQTT broker settings in configuration
- MQTT service availability check only runs when using HA MQTT (not custom brokers)

### Fixed
- AppArmor profile name now matches add-on slug (was causing loading errors)
- Removed nested AppArmor profile structure
- Simplified configuration schema for better user experience

## [0.3.0] - 2025-12-02

### Added
- P **Position Control**: Full slider support for setting door position (0-100%)
  - New MQTT topics: `position` and `set_position`
  - Real-time position reporting with 5% granularity
  - Support for common presets (Pet Mode 20%, Delivery Mode 68%, Ventilation 5-10%)
- MQTT prefix configuration option (`mqtt_prefix`)
- Custom MQTT broker support (optional, defaults to HA MQTT service)
- Watchdog monitoring on MQTT TCP port
- Comprehensive unit tests for position mapping
- Complete architecture documentation

### Changed
- Updated add-on name to "SmartDoor MQTT Bridge"
- Improved add-on description
- Enhanced MQTT configuration with nested schema
- Set `startup` to `application` and `boot` to `auto` per HA best practices
- Updated AppArmor profile with correct service names and network permissions
- Improved error handling throughout codebase

### Fixed
- Critical race condition in MQTT command handler
- Aggressive Fatal() calls replaced with graceful error handling
- Thread-safe device FSM map access with RWMutex
- Better error context in crypto operations
- Documentation gaps filled with comprehensive guides

### Documentation
- Added `POSITION_CONTROL.md` with usage examples
- Added `IMPROVEMENTS.md` summarizing all enhancements
- Updated `README.md` with complete architecture documentation
- Created `ICON_README.md` for visual assets guidance

## [0.2.0] - Previous Release

### Added
- Initial MQTT integration
- Basic FSM state management
- Multi-architecture support

### Fixed
- MQTT connection resilience improvements
- Device state tracking

## [0.1.9] - Initial Release

### Added
- SmartDoor device integration
- Home Assistant MQTT discovery
- Basic door control (open/close/stop)
