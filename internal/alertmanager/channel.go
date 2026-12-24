package alertmanager

import "fmt"

// Channel is a way to reach a receiver.
type Channel struct {
	// Type is the one of the setting: slack for slack_configs.
	Type string
	// Index is the position among the channels of this type.
	Index        int
	SendResolved bool
	// Config is the configuration of the channel, such as Slack.
	Config any
}

// String returns a name such as slack[0].
func (c Channel) String() string { return fmt.Sprintf("%s[%d]", c.Type, c.Index) }

// Channels returns all the channels.
func (r Receiver) Channels() []Channel {
	var all []Channel
	for i, c := range r.Discord {
		all = append(all, Channel{"discord", i, c.SendResolved, c})
	}
	for i, c := range r.Email {
		all = append(all, Channel{"email", i, c.SendResolved, c})
	}
	for i, c := range r.MSTeams {
		all = append(all, Channel{"msteams", i, c.SendResolved, c})
	}
	for i, c := range r.MSTeamsV2 {
		all = append(all, Channel{"msteamsv2", i, c.SendResolved, c})
	}
	for i, c := range r.RocketChat {
		all = append(all, Channel{"rocketchat", i, c.SendResolved, c})
	}
	for i, c := range r.Slack {
		all = append(all, Channel{"slack", i, c.SendResolved, c})
	}
	for i, c := range r.Telegram {
		all = append(all, Channel{"telegram", i, c.SendResolved, c})
	}
	for i, c := range r.Webhook {
		all = append(all, Channel{"webhook", i, c.SendResolved, c})
	}
	for i, c := range r.GoogleChat {
		all = append(all, Channel{"googlechat", i, c.SendResolved, c})
	}
	for i, c := range r.Gotify {
		all = append(all, Channel{"gotify", i, c.SendResolved, c})
	}
	for i, c := range r.Ntfy {
		all = append(all, Channel{"ntfy", i, c.SendResolved, c})
	}
	return all
}
