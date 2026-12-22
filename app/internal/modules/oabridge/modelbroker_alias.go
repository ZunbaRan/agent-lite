package oabridge

import "agentlite/internal/modelbroker"

// Type aliases bridge clean-room Studio handlers directly to Agent Lite's host modelbroker.
type (
	Broker         = modelbroker.Broker
	Tier           = modelbroker.Tier
	ResponseFormat = modelbroker.ResponseFormat
	Message        = modelbroker.Message
	Caller         = modelbroker.Caller
	ChatRequest    = modelbroker.ChatRequest
	ChatResponse   = modelbroker.ChatResponse
	ChatEvent      = modelbroker.ChatEvent
	Capabilities   = modelbroker.Capabilities
	UsageSnapshot  = modelbroker.UsageSnapshot
)

const (
	TierFast    = modelbroker.TierFast
	TierDefault = modelbroker.TierDefault
	TierQuality = modelbroker.TierQuality
	TierVision  = modelbroker.TierVision
)
