package ui

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/app"
	"github.com/shenming0821/Sasa/internal/attachment"
	"github.com/shenming0821/Sasa/internal/peer"
)

type peerReference struct {
	ID      string `json:"id"`
	Role    string `json:"role"`
	Preview string `json:"preview"`
	Images  int    `json:"images,omitempty"`
}

func shareable(m *app.Message) bool {
	return m.ID != "" && (m.Role == "user" || m.Role == "assistant") && m.Tool == nil && m.Interaction == nil &&
		!m.ContextCompaction && m.Delivery != "unsent" && m.Delivery != "queued" && m.Delivery != "pending" &&
		(m.Text != "" || len(m.Images) > 0)
}

func (s *session) peerReferences() []peerReference {
	var refs []peerReference
	for i := len(s.State.Messages) - 1; i >= 0 && len(refs) < 20; i-- {
		m := s.State.Messages[i]
		if shareable(m) {
			refs = append(refs, peerReference{m.ID, m.Role, fmt.Sprintf("%.60s", conversationText(m)), len(m.Images)})
		}
	}
	return refs
}

// Resolve references against the sending session only. Files stay workspace
// references so the recipient's own runtime controls access.
func (s *session) shareContext(message string, selection *peer.ContextSelection) (string, []attachment.Image, error) {
	if selection == nil {
		return message, nil, nil
	}
	var body strings.Builder
	body.WriteString(message)
	var images []attachment.Image
	messages := s.State.Messages
	start := len(messages)
	turns := 0
	for start > 0 && turns < selection.RecentTurns {
		start--
		if m := messages[start]; shareable(m) && m.Role == "user" {
			turns++
		}
	}
	found := map[string]bool{}
	for i, m := range messages {
		if !shareable(m) {
			continue
		}
		found[m.ID] = true
		if i >= start || slices.Contains(selection.Messages, m.ID) {
			fmt.Fprintf(&body, "\n\n【引用 · %s】\n%s", m.Role, conversationText(m))
		}
		if slices.Contains(selection.Images, m.ID) {
			if len(m.Images) == 0 {
				return "", nil, fmt.Errorf("消息 %s 没有图片", m.ID)
			}
			images = append(images, m.Images...)
		}
		if body.Len() > 64<<10 || len(images) > attachment.MaxImages {
			return "", nil, fmt.Errorf("请缩小引用范围，最多 64 KiB 和 %d 张图片", attachment.MaxImages)
		}
	}
	for _, ids := range [][]string{selection.Messages, selection.Images} {
		for _, id := range ids {
			if !found[id] {
				return "", nil, fmt.Errorf("引用消息已失效 %s", id)
			}
		}
	}
	for _, path := range selection.Files {
		if !filepath.IsLocal(path) || strings.ContainsAny(path, "\r\n\x00") {
			return "", nil, fmt.Errorf("请输入工作区内的相对路径")
		}
		fmt.Fprintf(&body, "\n文件 @%s", escapeFileReferencePath(filepath.Clean(path)))
	}
	if selection.Code != "" {
		fmt.Fprintf(&body, "\n\n【代码】\n%s", selection.Code)
	}
	if selection.Diff != "" {
		fmt.Fprintf(&body, "\n\n【Diff】\n%s", selection.Diff)
	}
	for _, name := range selection.Skills {
		if name == "" || strings.ContainsAny(name, " \t\r\n/$") {
			return "", nil, fmt.Errorf("技能名称无效")
		}
		fmt.Fprintf(&body, "\n请调用技能 $%s", name)
	}
	if body.Len() > 64<<10 {
		return "", nil, fmt.Errorf("任务和引用合计超过 64 KiB")
	}
	return body.String(), images, nil
}

func resolvePeerSkills(ctx context.Context, backend Backend, key agent.CacheKey, names []string) ([]agent.Skill, error) {
	skills, commands, err := readCompletionCatalog(ctx, backend, key, false)
	var selected []agent.Skill
	for _, name := range names {
		if key.Agent == agent.Claude && slices.ContainsFunc(commands, func(c agent.Command) bool { return c.IsSkill && c.Name == name }) {
			// Claude invokes its Skill tool by name from the task text.
			continue
		}
		i := slices.IndexFunc(skills, func(s agent.Skill) bool { return s.Enabled && s.Name == name && s.Path != "" })
		if i < 0 {
			if err != nil {
				return nil, err
			}
			return nil, fmt.Errorf("目标会话没有可用技能 %s", name)
		}
		selected = append(selected, skills[i])
	}
	return selected, nil
}
