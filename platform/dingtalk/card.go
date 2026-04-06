package dingtalk

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/chenhg5/cc-connect/core"
)

// renderInteractiveCard converts a core.Card into DingTalk's interactiveCard JSON format.
// Reference: https://open.dingtalk.com/document/orgapp/interactive-cards
// This uses the newer interactiveCard format which supports callbacks.
func (p *Platform) renderInteractiveCard(card *core.Card, sessionKey string) (string, error) {
	if card == nil {
		return "", fmt.Errorf("card is nil")
	}

	// Build header
	var title string
	if card.Header != nil && card.Header.Title != "" {
		title = card.Header.Title
	} else {
		title = "cc-connect"
	}

	// Build markdown content
	var markdownContent strings.Builder

	for _, elem := range card.Elements {
		switch e := elem.(type) {
		case core.CardMarkdown:
			markdownContent.WriteString(e.Content)
			markdownContent.WriteString("\n\n")
		case core.CardDivider:
			markdownContent.WriteString("---\n\n")
		case core.CardListItem:
			markdownContent.WriteString(fmt.Sprintf("**%s**\n\n", e.Text))
		case core.CardNote:
			markdownContent.WriteString(fmt.Sprintf("> %s\n\n", e.Text))
		case core.CardSelect:
			opts := make([]string, 0, len(e.Options))
			for _, opt := range e.Options {
				opts = append(opts, opt.Text)
			}
			markdownContent.WriteString(fmt.Sprintf("**%s**: %s\n\n", e.Placeholder, strings.Join(opts, " | ")))
		case core.CardActions:
			// Buttons handled separately
		}
	}

	if markdownContent.Len() == 0 {
		markdownContent.WriteString(" ")
	}

	// Build buttons for interactiveCard
	// Format: [{"text": "label", "key": "action_key", "action": "value", "type": "primary/default/danger"}]
	var buttons []map[string]any
	for _, elem := range card.Elements {
		if actions, ok := elem.(core.CardActions); ok {
			for _, btn := range actions.Buttons {
				btnType := btn.Type
				if btnType == "" {
					btnType = "default"
				}
				buttons = append(buttons, map[string]any{
					"text":   btn.Text,
					"key":    generateButtonKey(btn.Value),
					"action": btn.Value,
					"type":   btnType,
				})
			}
		}
	}

	// Build the interactive card structure
	// DingTalk interactiveCard format supports callback-based button clicks
	cardData := map[string]any{
		"cardType": "standard",
		"title":    title,
		"content": []map[string]any{
			{
				"tagName": "markdown",
				"text":    markdownContent.String(),
			},
		},
	}

	// Add buttons if present
	if len(buttons) > 0 {
		cardData["buttonList"] = buttons
	}

	// Add anchor for callback identification
	if sessionKey != "" {
		cardData["outGoingRobotContext"] = map[string]string{
			"session_key": sessionKey,
		}
	}

	data, err := json.Marshal(cardData)
	if err != nil {
		return "", fmt.Errorf("marshal card struct: %w", err)
	}

	return string(data), nil
}

func generateButtonKey(action string) string {
	// Generate a unique key for each button action
	// DingTalk requires button keys to be unique within a card
	key := action
	key = strings.ReplaceAll(key, "/", "_")
	key = strings.ReplaceAll(key, ":", "_")
	key = strings.ReplaceAll(key, " ", "_")
	if len(key) > 32 {
		key = key[:32]
	}
	return key
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// renderCardAsMarkdown converts a core.Card to markdown text for DingTalk Stream mode.
// DingTalk Stream mode does not support interactiveCard msgtype, so we render as markdown.
func renderCardAsMarkdown(card *core.Card) string {
	if card == nil {
		return " "
	}

	var sb strings.Builder

	// Header
	if card.Header != nil && card.Header.Title != "" {
		sb.WriteString("## ")
		sb.WriteString(card.Header.Title)
		sb.WriteString("\n\n")
	}

	// Elements
	for _, elem := range card.Elements {
		switch e := elem.(type) {
		case core.CardMarkdown:
			sb.WriteString(e.Content)
			sb.WriteString("\n\n")
		case core.CardDivider:
			sb.WriteString("---\n\n")
		case core.CardNote:
			sb.WriteString("> ")
			sb.WriteString(e.Text)
			sb.WriteString("\n\n")
		case core.CardListItem:
			sb.WriteString("**")
			sb.WriteString(e.Text)
			sb.WriteString("**\n\n")
		case core.CardActions:
			// Render buttons as text links
			for i, btn := range e.Buttons {
				sb.WriteString(fmt.Sprintf("[%s]", btn.Text))
				if i < len(e.Buttons)-1 {
					sb.WriteString("  ")
				}
			}
			sb.WriteString("\n\n")
		case core.CardSelect:
			opts := make([]string, 0, len(e.Options))
			for _, opt := range e.Options {
				opts = append(opts, opt.Text)
			}
			sb.WriteString(fmt.Sprintf("**%s**: %s\n\n", e.Placeholder, strings.Join(opts, " | ")))
		}
	}

	return sb.String()
}

// SendCard sends a structured card as a new message to the chat.
// Implements core.CardSender interface.
// NOTE: DingTalk Stream mode does not support interactiveCard via sessionWebhook.
// We fallback to markdown text rendering.
func (p *Platform) SendCard(ctx context.Context, rctx any, card *core.Card) error {
	rc, ok := rctx.(replyContext)
	if !ok {
		return fmt.Errorf("dingtalk: invalid reply context type %T", rctx)
	}

	if card == nil {
		return fmt.Errorf("dingtalk: SendCard: card is nil")
	}

	// DingTalk Stream mode: sessionWebhook does NOT support interactiveCard msgtype
	// Fallback to markdown text
	markdownText := renderCardAsMarkdown(card)
	payload := map[string]any{
		"msgtype": "markdown",
		"markdown": map[string]string{
			"title": card.Header.Title,
			"text":  markdownText,
		},
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("dingtalk: marshal markdown message: %w", err)
	}

	slog.Debug("dingtalk: sending markdown (card fallback)", "webhook", rc.sessionWebhook)

	req, err := http.NewRequestWithContext(ctx, "POST", rc.sessionWebhook, strings.NewReader(string(body)))
	if err != nil {
		return fmt.Errorf("dingtalk: create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := core.HTTPClient.Do(req)
	if err != nil {
		return fmt.Errorf("dingtalk: send request: %w", err)
	}
	defer resp.Body.Close()

	respBody, _ := io.ReadAll(resp.Body)
	slog.Debug("dingtalk: markdown send response", "status", resp.StatusCode, "body", string(respBody))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("dingtalk: send failed: status=%d, body=%s", resp.StatusCode, string(respBody))
	}

	slog.Debug("dingtalk: markdown sent successfully", "user", rc.senderStaffId)
	return nil
}

// ReplyCard sends a structured card as a reply to the original message.
// Implements core.CardSender interface.
func (p *Platform) ReplyCard(ctx context.Context, rctx any, card *core.Card) error {
	return p.SendCard(ctx, rctx, card)
}

// Ensure Platform implements CardSender
var _ core.CardSender = (*Platform)(nil)
