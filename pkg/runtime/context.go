package runtime

import (
	"encoding/json"
	"strings"

	"github.com/Shonei/agents/pkg/core"
)

const (
	charsPerTokenEstimate = 4
	defaultMediaTokens    = 258
)

// ContextItem describes a single named item (e.g. a tool or instruction file)
// and its estimated token footprint in the model context.
type ContextItem struct {
	Name   string
	Tokens int
}

// MessageBreakdown summarizes estimated token usage across conversation history blocks.
type MessageBreakdown struct {
	MessageCount     int
	TotalTokens      int
	UserTokens       int
	AssistantTokens  int
	ToolCallTokens   int
	ToolCallCount    int
	ToolResultTokens int
	ToolResultCount  int
	MediaTokens      int
	MediaCount       int
}

// ContextBreakdown describes the estimated token composition of the next model request.
type ContextBreakdown struct {
	SystemPromptTokens        int
	ProjectInstructionsTokens int
	InstructionFiles          []ContextItem
	SkillsTokens              int
	SkillNames                []string
	ToolsTokens               int
	Tools                     []ContextItem
	ServerTools               []string
	Messages                  MessageBreakdown
	TotalEstimatedTokens      int
}

// InspectContext returns an estimated token breakdown of everything sent to the
// model on the next request: base system prompt, project instructions, skills,
// tool definitions, server tools, and conversation history.
func (s *Session) InspectContext() ContextBreakdown {
	var b ContextBreakdown

	if base := strings.TrimSpace(s.systemPrompt); base != "" {
		b.SystemPromptTokens = estimateTokens(base)
	}

	if s.projectInstructions != "" {
		b.ProjectInstructionsTokens = estimateTokens(s.projectInstructions)
		b.InstructionFiles = make([]ContextItem, 0, len(s.instructionFiles))
		for _, f := range s.instructionFiles {
			b.InstructionFiles = append(b.InstructionFiles, ContextItem{
				Name:   f.RelPath,
				Tokens: estimateTokens(f.Content),
			})
		}
	}

	if s.skills != nil {
		if skillSection := s.skills.FormatPromptSection(); skillSection != "" {
			b.SkillsTokens = estimateTokens(skillSection)
		}
		for _, sk := range s.skills.List() {
			b.SkillNames = append(b.SkillNames, sk.Name)
		}
	}

	if s.tools != nil {
		defs := s.tools.Definitions()
		b.Tools = make([]ContextItem, 0, len(defs))
		for _, def := range defs {
			toks := estimateToolDefinitionTokens(def)
			b.Tools = append(b.Tools, ContextItem{
				Name:   def.Name,
				Tokens: toks,
			})
			b.ToolsTokens += toks
		}
	}

	if len(s.serverTools) > 0 {
		b.ServerTools = make([]string, 0, len(s.serverTools))
		for _, st := range s.serverTools {
			b.ServerTools = append(b.ServerTools, st.Name)
		}
	}

	history := s.History()
	b.Messages = inspectMessages(history)

	b.TotalEstimatedTokens = b.SystemPromptTokens +
		b.ProjectInstructionsTokens +
		b.SkillsTokens +
		b.ToolsTokens +
		b.Messages.TotalTokens

	return b
}

func inspectMessages(history []core.Message) MessageBreakdown {
	mb := MessageBreakdown{
		MessageCount: len(history),
	}

	for _, msg := range history {
		for _, blk := range msg.Blocks {
			switch blk.Type {
			case core.ContentTypeText:
				toks := estimateTokens(blk.Text)
				if msg.Role == core.RoleAssistant {
					mb.AssistantTokens += toks
				} else {
					mb.UserTokens += toks
				}

			case core.ContentTypeImage, core.ContentTypeFile:
				if blk.Blob != nil {
					mb.MediaCount++
					mb.MediaTokens += estimateMediaTokens(blk.Blob.MimeType, len(blk.Blob.Data), 0)
				}

			case core.ContentTypeToolUse:
				if blk.ToolUse == nil {
					continue
				}
				mb.ToolCallCount++
				mb.ToolCallTokens += estimateTokens(blk.ToolUse.Name) + estimateBytesTokens(len(blk.ToolUse.Input))

			case core.ContentTypeToolResult:
				if blk.ToolResult == nil {
					continue
				}
				mb.ToolResultCount++
				mb.ToolResultTokens += estimateTokens(blk.ToolResult.Name) + estimateTokens(blk.ToolResult.Content)
				for _, att := range blk.ToolResult.Attachments {
					if att.Data == "" && att.SizeBytes == 0 {
						continue
					}
					mb.MediaCount++
					mb.MediaTokens += estimateMediaTokens(att.MimeType, len(att.Data), att.SizeBytes)
				}
			}
		}
	}

	mb.TotalTokens = mb.UserTokens +
		mb.AssistantTokens +
		mb.ToolCallTokens +
		mb.ToolResultTokens +
		mb.MediaTokens

	return mb
}

func estimateToolDefinitionTokens(def core.ToolDefinition) int {
	raw, err := json.Marshal(def)
	if err != nil {
		return estimateTokens(def.Name) + estimateTokens(def.Description)
	}

	return estimateBytesTokens(len(raw))
}

func estimateTokens(s string) int {
	return estimateBytesTokens(len(s))
}

func estimateBytesTokens(n int) int {
	if n <= 0 {
		return 0
	}

	return (n + charsPerTokenEstimate - 1) / charsPerTokenEstimate
}

func estimateMediaTokens(mimeType string, base64Len int, sizeBytes int64) int {
	if strings.HasPrefix(strings.ToLower(mimeType), "image/") {
		return defaultMediaTokens
	}

	rawBytes := int(sizeBytes)
	if rawBytes <= 0 && base64Len > 0 {
		rawBytes = (base64Len * 3) / 4
	}

	est := rawBytes / 16
	if est < defaultMediaTokens {
		return defaultMediaTokens
	}

	return est
}
