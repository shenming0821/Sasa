package ui

import (
	"fmt"
	"html"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/egoist/mygo/ui/markdown/parser"
	"github.com/fsnotify/fsnotify"
)

type messageFileAutolinks struct {
	cwd, source, text string
	workspaceRevision uint64
	insertions        []messageLinkInsertion
	directories       map[string]bool
	watcher           *fsnotify.Watcher
	watchPending      bool
}

type messageLinkInsertion struct {
	at, length int
}

func (links *messageFileAutolinks) render(cwd, source string, workspaceRevision uint64) string {
	if links.cwd == cwd && links.source == source && links.workspaceRevision == workspaceRevision {
		return links.text
	}
	links.cwd, links.source, links.text = cwd, source, source
	links.workspaceRevision = workspaceRevision
	links.insertions = links.insertions[:0]
	links.directories = make(map[string]bool)
	links.watchPending = true
	if !filepath.IsAbs(cwd) || !strings.Contains(source, "`") {
		return source
	}

	doc := parser.Parse(source)
	var text strings.Builder
	offset, runes := 0, 0
	for block := 0; block < doc.Len(); block++ {
		inlines := doc.Inlines(block)
		for index := 0; index < len(inlines); {
			inline := inlines[index]
			if inline.Kind == parser.Link || inline.Kind == parser.Image {
				index = inline.Next
				continue
			}
			index++
			if inline.Kind != parser.Code || strings.ContainsAny(source[inline.Start:inline.End], "\r\n") {
				continue
			}
			links.referenceDirectory(cwd, inline.Text)
			destination := existingMessageFile(cwd, inline.Text)
			if destination == "" {
				continue
			}
			prefix, suffix := "[", "](<"+html.EscapeString(destination)+">)"
			before, label := source[offset:inline.Start], source[inline.Start:inline.End]
			if hasUnescapedImageMarker(source, inline.Start) {
				before = before[:len(before)-1]
				text.WriteString(before)
				runes += utf8.RuneCountInString(before)
				links.insertions = append(links.insertions, messageLinkInsertion{runes, 1})
				text.WriteString(`\`)
				before = "!"
			}
			runes += utf8.RuneCountInString(before)
			links.insertions = append(links.insertions, messageLinkInsertion{runes, len(prefix)})
			runes += utf8.RuneCountInString(label)
			links.insertions = append(links.insertions, messageLinkInsertion{runes, utf8.RuneCountInString(suffix)})
			text.WriteString(before)
			text.WriteString(prefix)
			text.WriteString(label)
			text.WriteString(suffix)
			offset = inline.End
		}
	}
	if offset > 0 {
		text.WriteString(source[offset:])
		links.text = text.String()
	}
	return links.text
}

func (links *messageFileAutolinks) referenceDirectory(cwd, reference string) {
	path := reference
	if strings.Contains(reference, "://") {
		_, resolved, _, err := messageFileLink(cwd, reference)
		if err != nil || resolved == "" {
			return
		}
		path = resolved
	} else if name, location := localMessageFileLocation(reference); location != nil {
		path = name
	}
	path = absoluteMessagePath(cwd, path)
	for directory := filepath.Dir(path); ; directory = filepath.Dir(directory) {
		links.directories[directory] = true
		if directory == cwd || directory == filepath.Dir(directory) {
			break
		}
	}
}

func (links *messageFileAutolinks) watchFiles(a *App) {
	if len(links.directories) == 0 {
		return
	}
	page := a.workspace(links.cwd)
	if !links.watchPending && page.watcher == links.watcher {
		return
	}
	a.startWatcher(page)
	if page.watcher == nil {
		return
	}
	watched := make(map[string]bool)
	for _, directory := range page.watcher.WatchList() {
		watched[directory] = true
	}
	for directory := range links.directories {
		if !watched[directory] {
			_ = page.watcher.Add(directory)
		}
	}
	links.watcher, links.watchPending = page.watcher, false
}

func hasUnescapedImageMarker(source string, start int) bool {
	if start == 0 || source[start-1] != '!' {
		return false
	}
	index := start - 2
	for index >= 0 && source[index] == '\\' {
		index--
	}
	return (start-index-2)%2 == 0
}

func (links *messageFileAutolinks) searchRange(original [2]int) [2]int {
	mapped := original
	for _, insertion := range links.insertions {
		if insertion.at <= original[0] {
			mapped[0] += insertion.length
		}
		if insertion.at < original[1] {
			mapped[1] += insertion.length
		}
	}
	return mapped
}

func existingMessageFile(cwd, reference string) string {
	if reference == "" || strings.ContainsAny(reference, "\x00\r\n") || strings.HasPrefix(reference, "//") {
		return ""
	}
	var path string
	var location *fileLocation
	if strings.Contains(reference, "://") {
		_, resolved, position, err := messageFileLink(cwd, reference)
		if err != nil || !regularMessageFile(resolved) {
			return ""
		}
		path, location = resolved, position
	} else {
		path = absoluteMessagePath(cwd, reference)
		if !regularMessageFile(path) {
			name, position := localMessageFileLocation(reference)
			if name == "" || position == nil {
				return ""
			}
			path, location = absoluteMessagePath(cwd, name), position
			if !regularMessageFile(path) {
				return ""
			}
		}
	}
	destination := url.URL{Scheme: "file", Path: path}
	destination.RawPath = strings.ReplaceAll(destination.EscapedPath(), ":", "%3A")
	if location != nil {
		destination.Fragment = fmt.Sprintf("L%dC%d", location.line, location.column)
	}
	return destination.String()
}

func localMessageFileLocation(reference string) (string, *fileLocation) {
	if index := strings.LastIndexByte(reference, '#'); index >= 0 {
		if match := messageFileLocationFragment.FindStringSubmatch(reference[index+1:]); match != nil {
			return reference[:index], parseMessageFileLocation(match)
		}
	}
	if match := messageFileLocationSuffix.FindStringSubmatch(reference); match != nil {
		return strings.TrimSuffix(reference, match[0]), parseMessageFileLocation(match)
	}
	return "", nil
}

func regularMessageFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}
