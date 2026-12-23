package opsagent

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"
	"github.com/wafflestudio/dicoco/internal/discord"
	"github.com/wafflestudio/dicoco/internal/harness"
)

const maxListedThreads = 60

var errNoServer = errors.New("운영팀 서버를 확인하지 못했습니다. 잠시 뒤 다시 시도하세요")

// readable returns the channels of this server whose messages the bot can read.
func (t *turn) readable(ctx context.Context) ([]*discordgo.Channel, error) {
	if t.r.guildID == "" {
		return nil, errNoServer
	}
	all, err := t.h.discord.GuildChannels(t.r.guildID, discordgo.WithContext(ctx))
	if err != nil {
		return nil, fmt.Errorf("채널 목록을 읽지 못했습니다: %w", err)
	}
	const needed = discordgo.PermissionViewChannel | discordgo.PermissionReadMessageHistory
	var channels []*discordgo.Channel
	for _, channel := range all {
		switch channel.Type {
		case discordgo.ChannelTypeGuildText, discordgo.ChannelTypeGuildNews, discordgo.ChannelTypeGuildForum:
			permissions, err := t.h.discord.UserChannelPermissions(t.r.botID, channel.ID, discordgo.WithContext(ctx))
			if err == nil && permissions&needed == needed {
				channels = append(channels, channel)
			}
		}
	}
	return channels, nil
}

// lastMessage returns when a channel was last used, or the zero time.
func lastMessage(channel *discordgo.Channel) time.Time {
	at, err := discordgo.SnowflakeTimestamp(channel.LastMessageID)
	if err != nil {
		return time.Time{}
	}
	return at
}

func (t *turn) discordChannels() harness.Tool {
	return define("discord_channels", "List the Discord channels and active threads you can read, most recently used first. Archived threads are not listed; discord_search finds messages in them.", "", "",
		func(ctx context.Context, _ struct{}) (string, error) {
			channels, err := t.readable(ctx)
			if err != nil {
				return "", err
			}
			recent := func(a, b *discordgo.Channel) int { return lastMessage(b).Compare(lastMessage(a)) }
			slices.SortStableFunc(channels, recent)
			names := make(map[string]string, len(channels))
			var s strings.Builder
			fmt.Fprintf(&s, "채널 %d개\n", len(channels))
			line := func(channel *discordgo.Channel, note string) {
				last := "메시지 없음"
				if at := lastMessage(channel); !at.IsZero() {
					last = "마지막 글 " + stamp(at)
				}
				fmt.Fprintf(&s, "- #%s%s | %s | https://discord.com/channels/%s/%s\n", channel.Name, note, last, t.r.guildID, channel.ID)
			}
			for _, channel := range channels {
				names[channel.ID] = channel.Name
				note := ""
				if channel.ID == t.h.ChannelID {
					note = " (운영팀 채널)"
				}
				if channel.Topic != "" {
					note += " (" + clip(strings.Join(strings.Fields(channel.Topic), " "), 80) + ")"
				}
				line(channel, note)
			}
			active, err := t.h.discord.GuildThreadsActive(t.r.guildID, discordgo.WithContext(ctx))
			if err != nil || active == nil {
				log.Printf("[opsagent] list threads: %v", err)
				s.WriteString("스레드 목록은 읽지 못했습니다.\n")
				return s.String(), nil
			}
			threads := slices.DeleteFunc(active.Threads, func(thread *discordgo.Channel) bool { return names[thread.ParentID] == "" })
			slices.SortStableFunc(threads, recent)
			fmt.Fprintf(&s, "활성 스레드 %d개", len(threads))
			if len(threads) > maxListedThreads {
				threads = threads[:maxListedThreads]
				fmt.Fprintf(&s, " 중 최근 %d개", maxListedThreads)
			}
			s.WriteString("\n")
			for _, thread := range threads {
				line(thread, " (#"+names[thread.ParentID]+")")
			}
			return s.String(), nil
		})
}

func (t *turn) discordSearch() harness.Tool {
	return define("discord_search", "Search messages in every Discord channel and thread of this server that you can read, newest first. Use discord_read with a result's link to see the conversation around it.",
		`"words":{"type":"string","description":"Words the message contains. Use few words; try other wordings separately. Omit to list everything in a period."},
		"link":{"type":"string","description":"Only this channel or thread: a link or ID. A channel may not include its threads."},
		"from":{"type":"string","description":"First date, YYYY-MM-DD"},
		"to":{"type":"string","description":"Last date, YYYY-MM-DD"},
		"offset":{"type":"integer","description":"Skip this many results to see the next page"}`, "",
		func(ctx context.Context, a struct {
			Words  string `json:"words"`
			Link   string `json:"link"`
			From   string `json:"from"`
			To     string `json:"to"`
			Offset int    `json:"offset"`
		}) (string, error) {
			search := discord.Search{Content: strings.TrimSpace(a.Words), Offset: max(0, a.Offset)}
			var err error
			if a.Link != "" {
				if search.ChannelID, _, err = parseLink(a.Link); err != nil {
					return "", err
				}
			}
			if a.From != "" {
				if search.After, err = time.ParseInLocation(time.DateOnly, a.From, kst); err != nil {
					return "", errors.New("from은 YYYY-MM-DD 형식이어야 합니다")
				}
			}
			if a.To != "" {
				if search.Before, err = time.ParseInLocation(time.DateOnly, a.To, kst); err != nil {
					return "", errors.New("to는 YYYY-MM-DD 형식이어야 합니다")
				}
				search.Before = search.Before.AddDate(0, 0, 1)
			}
			if search == (discord.Search{Offset: search.Offset}) {
				return "", errors.New("words, link, from, to 중 하나는 필요합니다")
			}
			if t.r.guildID == "" {
				return "", errNoServer
			}
			result, err := discord.SearchMessages(ctx, t.h.discord, t.r.guildID, search)
			if err != nil {
				return "", fmt.Errorf("Discord 검색 실패: %w", err)
			}
			names := make(map[string]string)
			if len(result.Messages) > 0 {
				channels, err := t.readable(ctx)
				if err != nil {
					log.Printf("[opsagent] name search results: %v", err)
				}
				for _, channel := range channels {
					names[channel.ID] = channel.Name
				}
				for _, thread := range result.Threads {
					name := thread.Name
					if parent := names[thread.ParentID]; parent != "" {
						name = parent + " > " + name
					}
					names[thread.ID] = name
				}
			}
			var s strings.Builder
			fmt.Fprintf(&s, "검색 결과 약 %d개 중 %d개", result.Total, len(result.Messages))
			if next := search.Offset + discord.SearchLimit; next < result.Total {
				fmt.Fprintf(&s, ". 다음은 offset=%d", next)
			}
			s.WriteString("\n")
			if result.Indexing {
				s.WriteString("(Discord가 옛 메시지를 색인하는 중이라 빠진 결과가 있을 수 있습니다.)\n")
			}
			for _, m := range result.Messages {
				fmt.Fprintf(&s, "#%s %s https://discord.com/channels/%s/%s/%s\n", cmp.Or(names[m.ChannelID], m.ChannelID),
					clip(renderMessage(m, t.r.botID), 500), t.r.guildID, m.ChannelID, m.ID)
			}
			return s.String(), nil
		})
}

var discordLink = regexp.MustCompile(`discord(?:app)?\.com/channels/(\d+)/(\d+)(?:/(\d+))?`)

// parseLink returns the channel ID and, for a message link, the message ID.
func parseLink(link string) (channelID, messageID string, err error) {
	link = strings.TrimSpace(link)
	if m := discordLink.FindStringSubmatch(link); m != nil {
		return m[2], m[3], nil
	}
	if _, err := strconv.ParseUint(link, 10, 64); err != nil {
		return "", "", errors.New("Discord 링크나 채널 ID가 아닙니다")
	}
	return link, "", nil
}

func (t *turn) discordRead() harness.Tool {
	return define("discord_read", "Read messages of a Discord channel or thread of this server, oldest first. Without a link it reads this conversation's earlier messages.",
		`"link":{"type":"string","description":"Discord channel, thread or message link, or a channel ID"},
		"before":{"type":"string","description":"Only messages before this message ID, to page backwards"},
		"limit":{"type":"integer","description":"1-100, default 50"}`, "",
		func(ctx context.Context, a struct {
			Link   string `json:"link"`
			Before string `json:"before"`
			Limit  int    `json:"limit"`
		}) (string, error) {
			channelID, around := t.r.id, ""
			if a.Link != "" {
				var err error
				if channelID, around, err = parseLink(a.Link); err != nil {
					return "", err
				}
			}
			channel, err := t.h.discord.Channel(channelID, discordgo.WithContext(ctx))
			if err != nil {
				return "", fmt.Errorf("채널을 열 수 없습니다(권한이 없거나 삭제됨): %w", err)
			}
			if channelID != t.r.id && (t.r.guildID == "" || channel.GuildID != t.r.guildID) {
				return "", errors.New("이 서버의 채널이 아닙니다")
			}
			limit := 50
			if a.Limit > 0 {
				limit = min(a.Limit, 100)
			}
			before := strings.TrimPrefix(a.Before, "#")
			if before != "" {
				around = ""
			}
			messages, err := t.h.discord.ChannelMessages(channelID, limit, before, "", around, discordgo.WithContext(ctx))
			if err != nil {
				return "", fmt.Errorf("메시지를 읽지 못했습니다: %w", err)
			}
			if len(messages) == 0 {
				return "#" + channel.Name + ": 메시지가 없습니다.", nil
			}
			var s strings.Builder
			fmt.Fprintf(&s, "#%s, 메시지 %d개. 더 이전은 before=%s\n", channel.Name, len(messages), messages[len(messages)-1].ID)
			for i := len(messages) - 1; i >= 0; i-- {
				if m := messages[i]; m != nil && m.Author != nil {
					s.WriteString(renderMessage(m, t.r.botID))
					if m.Thread != nil {
						fmt.Fprintf(&s, " [스레드: https://discord.com/channels/%s/%s]", t.r.guildID, m.Thread.ID)
					}
					s.WriteString("\n")
				}
			}
			return s.String(), nil
		})
}
