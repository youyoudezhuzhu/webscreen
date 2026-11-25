package webservice

import sagent "webscreen/streamAgent"

// sagentConfigStub returns a minimal agent config for WebSocket tests.
// No agent is started by NewSubscriber, so the values only have to be stable.
func sagentConfigStub() sagent.AgentConfig {
	return sagent.AgentConfig{DriverConfig: map[string]string{"max_size": "1080"}}
}
