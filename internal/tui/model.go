package tui

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/atotto/clipboard"
	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/stopwatch"
	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/glamour"
	"github.com/charmbracelet/glamour/styles"
	"github.com/charmbracelet/lipgloss"
	"github.com/gleanwork/api-client-go/models/components"
	"github.com/gleanwork/glean-cli/internal/client"
	"github.com/gleanwork/glean-cli/internal/config"
	"github.com/gleanwork/glean-cli/internal/debug"
)

var (
	tuiLog   = debug.New("tui:init")
	parseLog = debug.New("stream:parse")
)

const (
	roleUser          = "user"
	roleAssistant     = "assistant"
	roleSystem        = "system"
	defaultDatasource = "glean"

	keyUp      = "ctrl+p"
	keyDown    = "ctrl+n"
	keyTab     = "tab"
	keyEsc     = "esc"
	keyNavUp   = "up"
	keyNavDown = "down"
	keyEnter   = "enter"
)

// streamStageMsg is sent from the API goroutine each time Glean signals a new
// thinking stage (Searching, Reading, Writing). Stages come from UPDATE messages
// in the NDJSON stream and are shown live in the viewport while content is collected.
type streamStageMsg struct {
	stage  string // "Searching", "Reading", "Writing", "Summarizing"
	detail string // optional detail text, e.g. "3 documents"
}

// streamContentMsg is sent from the API goroutine each time a CONTENT fragment
// arrives, allowing the TUI to display response text incrementally.
type streamContentMsg struct {
	content string
}

// streamCompleteMsg carries the complete collected response from a single API call.
type streamCompleteMsg struct {
	text    string   // all CONTENT message text concatenated
	sources []Source // all source citations collected
	chatID  *string  // Glean chatId for conversation continuity
	elapsed string   // formatted elapsed time, e.g. "12s"
	err     error
}

// Model is the Bubbletea model for the glean chat TUI.
type Model struct {
	// UI components
	viewport viewport.Model
	textarea textarea.Model
	spinner  spinner.Model
	renderer *glamour.TermRenderer

	// State
	cfg                *config.Config
	session            *Session
	ctx                context.Context
	identity           string                   // "email · host" shown in header + status
	version            string                   // build-time version shown in header
	conversationMsgs   []components.ChatMessage // full history sent on each turn (multi-turn context)
	chatID             *string                  // Glean chatId — server manages conversation context
	startTime          time.Time                // session start, for stats on quit
	stopwatch          stopwatch.Model          // tracks elapsed time during streaming; ticks every 1s
	lastCtrlC          time.Time                // for double ctrl+c detection
	showExitHint       bool                     // show "press ctrl+c again to exit" hint
	lastErr            error
	width              int
	height             int
	isStreaming        bool
	showHelp           bool
	historyIdx         int
	conversationActive bool

	// File picker state — active when user types @ in the input.
	showFilePicker  bool
	filePickerQuery string
	filePickerItems []string
	filePickerIdx   int
	attachedFiles   []attachedFile // files queued for next message

	// Slash command picker — active when user types / in the input.
	showSlashPicker bool
	slashPickerIdx  int
	slashCandidates []slashCmd

	agentMode       components.AgentEnum // agent used for API calls; changed by /mode command
	currentStage    string               // Glean thinking stage shown while streaming: "Searching", "Reading", etc.
	currentDetail   string               // optional detail for the current stage
	streamCh        chan tea.Msg         // channel from the API goroutine; nil when not streaming
	streamedContent string               // partial content accumulated from streamContentMsg during streaming

	// Mouse state
	mouseEnabled  bool // when true, mouse scrolling works but text selection requires Shift+drag
	showMouseHint bool // show hint about Shift+drag and ctrl+o toggle when user tries to select
}

// New creates a fully-initialized TUI model.
func New(cfg *config.Config, session *Session, identity, version string, ctx context.Context) (*Model, error) {
	ta := textarea.New()
	ta.Placeholder = "Message Glean…"
	ta.Focus()
	ta.ShowLineNumbers = false
	ta.CharLimit = 4096
	// shift+enter is terminal-dependent and unreliable; disable the claim.
	ta.KeyMap.InsertNewline.SetEnabled(false)
	ta.SetHeight(1)
	ta.Prompt = ""
	ta.FocusedStyle.CursorLine = lipgloss.NewStyle()
	ta.FocusedStyle.Prompt = lipgloss.NewStyle()

	vp := viewport.New(0, 0)

	sp := spinner.New()
	// Pulsing circle — expands and contracts like a glowing dot.
	sp.Spinner = spinner.Spinner{
		Frames: []string{"○", "◎", "●", "◉", "●", "◎"},
		FPS:    time.Second / 6,
	}
	sp.Style = styleStatusAccent

	renderer, err := newGlamourRenderer(100)
	if err != nil {
		tuiLog.Log("glamour renderer failed: %v (markdown rendering disabled)", err)
		renderer = nil
	} else {
		tuiLog.Log("glamour renderer initialized")
	}

	m := &Model{
		viewport:     vp,
		textarea:     ta,
		spinner:      sp,
		stopwatch:    stopwatch.New(),
		renderer:     renderer,
		cfg:          cfg,
		session:      session,
		identity:     identity,
		version:      version,
		ctx:          ctx,
		startTime:    time.Now(),
		historyIdx:   -1,
		agentMode:    components.AgentEnumAuto,
		mouseEnabled: true,
	}

	tuiLog.Log("session: %d prior turns", len(session.Turns))
	for _, turn := range session.Turns {
		m.addTurnToConversation(turn)
	}
	m.viewport.SetContent(m.renderConversation())
	m.viewport.GotoBottom()

	return m, nil
}

// Session returns the current session (used by cmd/root.go for post-exit stats).
func (m *Model) Session() *Session {
	return m.session
}

// Init implements tea.Model.
func (m *Model) Init() tea.Cmd {
	return tea.Batch(textarea.Blink, tea.EnableMouseCellMotion)
}

// Update implements tea.Model.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var (
		taCmd tea.Cmd
		vpCmd tea.Cmd
		spCmd tea.Cmd
	)

	switch msg := msg.(type) {

	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.recalculateLayout()

	case tea.KeyMsg:
		// Route navigation keys to the slash picker when it is open.
		if m.showSlashPicker {
			switch msg.String() {
			case keyNavUp, keyUp:
				if m.slashPickerIdx > 0 {
					m.slashPickerIdx--
				}
				return m, nil
			case keyNavDown, keyDown:
				if m.slashPickerIdx < len(m.slashCandidates)-1 {
					m.slashPickerIdx++
				}
				return m, nil
			case keyEnter, keyTab:
				return m.selectSlashItem()
			case keyEsc:
				m.showSlashPicker = false
				m.slashCandidates = nil
				m.slashPickerIdx = 0
				m.textarea.Reset()
				return m, nil
			}
		}

		// Route navigation keys to the file picker when it is open.
		if m.showFilePicker {
			switch msg.String() {
			case keyNavUp, keyUp:
				if m.filePickerIdx > 0 {
					m.filePickerIdx--
				}
				return m, nil
			case keyNavDown, keyDown:
				if m.filePickerIdx < len(m.filePickerItems)-1 {
					m.filePickerIdx++
				}
				return m, nil
			case keyEnter, keyTab:
				m.selectPickerItem()
				return m, nil
			case keyEsc:
				m.closePicker()
				return m, nil
			}
		}

		switch msg.String() {
		case keyEsc:
			if m.showHelp {
				m.showHelp = false
				return m, nil
			}
			if m.showExitHint {
				// Cancel the pending exit.
				m.showExitHint = false
				m.lastCtrlC = time.Time{}
				return m, nil
			}
			return m, tea.Quit

		case "ctrl+c":
			now := time.Now()
			if !m.lastCtrlC.IsZero() && now.Sub(m.lastCtrlC) < time.Second {
				// Second press within 1s — exit.
				return m, tea.Quit
			}
			m.lastCtrlC = now
			m.showExitHint = true
			return m, nil

		case "ctrl+h":
			m.showHelp = !m.showHelp
			return m, nil

		case "ctrl+o":
			m.mouseEnabled = !m.mouseEnabled
			m.showMouseHint = false
			var cmd tea.Cmd
			if m.mouseEnabled {
				cmd = tea.EnableMouseCellMotion
			} else {
				cmd = tea.DisableMouse
			}
			return m, cmd

		case "ctrl+l":
			m.lastErr = nil
			m.viewport.SetContent(m.renderConversation())
			// viewport stays at max height — already active
			return m, nil

		case "ctrl+r":
			m.session = &Session{}
			m.conversationMsgs = nil
			m.chatID = nil // reset server-side context so new session starts fresh
			m.lastErr = nil
			m.historyIdx = -1
			m.conversationActive = false
			m.showFilePicker = false
			m.filePickerItems = nil
			m.filePickerIdx = 0
			m.attachedFiles = nil
			m.showSlashPicker = false
			m.slashCandidates = nil
			m.slashPickerIdx = 0
			m.viewport.Height = 1 // will be resized by resizeViewportToContent on next render
			m.viewport.SetContent(m.renderConversation())
			m.resizeViewportToContent()
			return m, nil

		case "pgup", "pgdown":
			if m.session != nil && len(m.session.Turns) > 0 {
				m.viewport, vpCmd = m.viewport.Update(msg)
				return m, vpCmd
			}

		case "up":
			// Shell-style history nav when input is single-line.
			if !m.isStreaming && m.textarea.LineCount() <= 1 {
				msgs := userMessages(m.session.Turns)
				if len(msgs) > 0 {
					if m.historyIdx == -1 {
						m.historyIdx = len(msgs) - 1
					} else if m.historyIdx > 0 {
						m.historyIdx--
					}
					m.textarea.SetValue(msgs[m.historyIdx])
					m.textarea.CursorEnd()
					return m, nil
				}
			}
			// Fall through to viewport scroll.
			if m.session != nil && len(m.session.Turns) > 0 {
				m.viewport, vpCmd = m.viewport.Update(msg)
				return m, vpCmd
			}

		case "down":
			if !m.isStreaming && m.historyIdx >= 0 {
				msgs := userMessages(m.session.Turns)
				m.historyIdx++
				if m.historyIdx >= len(msgs) {
					m.historyIdx = -1
					m.textarea.SetValue("")
				} else {
					m.textarea.SetValue(msgs[m.historyIdx])
					m.textarea.CursorEnd()
				}
				return m, nil
			}
			if m.session != nil && len(m.session.Turns) > 0 {
				m.viewport, vpCmd = m.viewport.Update(msg)
				return m, vpCmd
			}

		case "ctrl+y":
			copied := false
			for i := len(m.session.Turns) - 1; i >= 0; i-- {
				if m.session.Turns[i].Role == roleAssistant {
					if err := clipboard.WriteAll(m.session.Turns[i].Content); err != nil {
						m.addSystemMessage("Copy failed: " + err.Error())
					} else {
						m.addSystemMessage("Copied last response to clipboard")
						copied = true
					}
					break
				}
			}
			if !copied && m.lastErr == nil {
				m.addSystemMessage("Nothing to copy")
			}
			return m, nil

		case "enter":
			if m.isStreaming {
				return m, nil
			}
			question := strings.TrimSpace(m.textarea.Value())
			if question == "" {
				return m, nil
			}
			m.textarea.Reset()
			m.historyIdx = -1

			// Slash commands are handled locally — no API call.
			if strings.HasPrefix(question, "/") {
				return m.handleSlashCommand(question)
			}

			m.isStreaming = true
			m.streamedContent = ""
			// Transition to active state: fix viewport at max height.
			// This only runs once per session — after this the viewport never resizes.
			if !m.conversationActive {
				m.conversationActive = true
				m.viewport.Height = m.maxViewportHeight()
			}

			// Build the API message — prepend file context if files are attached.
			// Display shows original question; Glean receives expanded content.
			apiContent := question
			if len(m.attachedFiles) > 0 {
				apiContent = buildFileContext(m.attachedFiles, question)
				m.attachedFiles = nil
			}

			// Display turn uses original question for clean viewport rendering.
			if err := m.session.AddTurn(roleUser, question, nil); err != nil {
				sessionLog.Log("save failed: %v", err)
			}

			// API message carries file context when present.
			apiText := apiContent
			m.conversationMsgs = append(m.conversationMsgs, components.ChatMessage{
				Author:      components.AuthorUser.ToPointer(),
				MessageType: components.MessageTypeContent.ToPointer(),
				Fragments:   []components.ChatMessageFragment{{Text: &apiText}},
			})

			m.viewport.SetContent(m.renderConversation())
			m.viewport.GotoBottom()

			apiCmd := m.callAPI() // sets up m.streamCh and returns listenStreamCh
			swCmd := m.stopwatch.Reset()
			return m, tea.Batch(m.spinner.Tick, apiCmd, swCmd, m.stopwatch.Start())
		}

	case stopwatch.TickMsg:
		// Stopwatch ticks every 1s while streaming — update elapsed display.
		m.stopwatch, spCmd = m.stopwatch.Update(msg)
		if m.isStreaming {
			m.viewport.SetContent(m.renderConversation())
			m.viewport.GotoBottom()
		}
		return m, spCmd

	case stopwatch.StartStopMsg:
		m.stopwatch, spCmd = m.stopwatch.Update(msg)
		return m, spCmd

	case stopwatch.ResetMsg:
		m.stopwatch, spCmd = m.stopwatch.Update(msg)
		return m, spCmd

	case streamContentMsg:
		m.streamedContent += msg.content
		m.viewport.SetContent(m.renderConversation())
		m.viewport.GotoBottom()
		return m, listenStreamCh(m.streamCh)

	case streamStageMsg:
		m.currentStage = msg.stage
		m.currentDetail = msg.detail
		m.viewport.SetContent(m.renderConversation())
		m.viewport.GotoBottom()
		return m, listenStreamCh(m.streamCh)

	case spinner.TickMsg:
		if m.isStreaming {
			m.spinner, spCmd = m.spinner.Update(msg)
			m.viewport.SetContent(m.renderConversation())
			m.viewport.GotoBottom()
			return m, spCmd
		}

	case streamCompleteMsg:
		m.isStreaming = false
		m.currentStage = ""
		m.currentDetail = ""
		m.streamedContent = ""
		m.streamCh = nil
		_ = m.stopwatch.Stop()
		if msg.chatID != nil {
			m.chatID = msg.chatID // use Glean's chatId for subsequent turns
			// Once chatId is active, only the latest user message is sent per turn.
			// Drop accumulated history — the server holds context server-side.
			m.conversationMsgs = nil
		}
		if msg.err != nil {
			m.lastErr = msg.err
		} else if msg.text != "" {
			turn := Turn{
				Role:    roleAssistant,
				Content: msg.text,
				Sources: msg.sources,
				Elapsed: msg.elapsed,
			}
			m.addTurnToConversation(turn)
			if err := m.session.AppendTurn(turn); err != nil {
				sessionLog.Log("save failed: %v", err)
			}
		}
		m.viewport.SetContent(m.renderConversation())
		m.viewport.GotoBottom()
		return m, nil

	// Mouse scroll events go to the viewport when there is content.
	case tea.MouseMsg:
		// Detect potential text selection attempts (click/drag, not scroll).
		// Show hint about Shift+drag and ctrl+o toggle when user drags with left button.
		if m.mouseEnabled && msg.Button == tea.MouseButtonLeft && msg.Action == tea.MouseActionMotion {
			m.showMouseHint = true
		}
		// Hide hint when button is released
		if msg.Action == tea.MouseActionRelease {
			m.showMouseHint = false
		}

		if m.session != nil && len(m.session.Turns) > 0 {
			m.viewport, vpCmd = m.viewport.Update(msg)
			return m, vpCmd
		}
	}

	// Auto-grow: expand textarea to max height before processing the key so
	// the internal viewport never scrolls (which would hide earlier lines).
	// After the key is processed, shrink to the actual wrapped line count.
	const maxInputLines = 6
	if _, isKey := msg.(tea.KeyMsg); isKey {
		prevHeight := m.textarea.Height()
		m.textarea.SetHeight(maxInputLines)
		m.textarea, taCmd = m.textarea.Update(msg)

		desired := m.textarea.LineInfo().Height
		if desired < 1 {
			desired = 1
		} else if desired > maxInputLines {
			desired = maxInputLines
		}
		m.textarea.SetHeight(desired)

		if desired != prevHeight && m.conversationActive {
			wasAtBottom := m.viewport.AtBottom()
			m.viewport.Height = m.maxViewportHeight()
			if wasAtBottom {
				m.viewport.GotoBottom()
			}
		}
	} else {
		m.textarea, taCmd = m.textarea.Update(msg)
	}

	// Key messages are routed to the viewport explicitly above (pgup, pgdown,
	// up, down). Never pass typing events here — viewport handles keys like
	// g, d, u which would cause content to jump while the user is typing.
	if _, isKey := msg.(tea.KeyMsg); !isKey {
		m.viewport, vpCmd = m.viewport.Update(msg)
	}
	// Update pickers based on current textarea value after each keystroke.
	if _, isKey := msg.(tea.KeyMsg); isKey {
		m.updateSlashPicker()
		if !m.showSlashPicker {
			m.updateFilePicker()
		}
	}

	return m, tea.Batch(taCmd, vpCmd)
}

// callAPI opens a streaming chat request and returns a cmd that listens on a
// channel. The goroutine sends streamStageMsg for each Glean thinking stage
// (UPDATE messages) so they appear live in the viewport, then sends a single
// streamCompleteMsg with the fully collected CONTENT response when done.
func (m *Model) callAPI() tea.Cmd {
	var msgs []components.ChatMessage
	if m.chatID != nil && len(m.conversationMsgs) > 0 {
		msgs = []components.ChatMessage{m.conversationMsgs[len(m.conversationMsgs)-1]}
	} else {
		msgs = make([]components.ChatMessage, len(m.conversationMsgs))
		copy(msgs, m.conversationMsgs)
	}
	chatID := m.chatID
	cfg := m.cfg
	ctx := m.ctx
	agentMode := m.agentMode

	ch := make(chan tea.Msg, 32)
	m.streamCh = ch

	go func() {
		defer close(ch)

		save := true
		modeDefault := components.ModeDefault
		req := components.ChatRequest{
			Messages: msgs,
			SaveChat: &save,
			AgentConfig: &components.AgentConfig{
				Agent: agentMode.ToPointer(),
				Mode:  modeDefault.ToPointer(),
			},
		}
		if chatID != nil {
			req.ChatID = chatID
		}
		body, err := client.StreamChat(ctx, cfg, req)
		if err != nil {
			ch <- streamCompleteMsg{err: err}
			return
		}
		defer body.Close()

		start := time.Now()
		var textBuf strings.Builder
		var sources []Source
		var returnedChatID *string
		var chatErr error
		seen := map[string]bool{}

		scanner := bufio.NewScanner(body)
		lineNum := 0
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			lineNum++
			if line == "" || line == "[DONE]" {
				continue
			}
			var resp components.ChatResponse
			if err := json.Unmarshal([]byte(line), &resp); err != nil {
				preview := line
				if len(preview) > 100 {
					preview = preview[:100] + "…"
				}
				parseLog.Log("skipped malformed line %d: %v (%.100s)", lineNum, err, preview)
				continue
			}
			if resp.ChatID != nil && returnedChatID == nil {
				returnedChatID = resp.ChatID
			}
			for _, apiMsg := range resp.Messages {
				if apiMsg.MessageType == nil {
					continue
				}
				switch *apiMsg.MessageType {
				case components.MessageTypeError:
					if chatErr == nil {
						chatErr = client.ChatMessageError(apiMsg)
					}
				case components.MessageTypeUpdate:
					// Extract Glean thinking stage and emit live to the TUI.
					for _, frag := range apiMsg.Fragments {
						if frag.Text != nil && *frag.Text != "" {
							if stage, detail := parseStageText(*frag.Text); stage != "" {
								ch <- streamStageMsg{stage: stage, detail: detail}
							}
						}
					}
				case components.MessageTypeContent:
					for _, frag := range apiMsg.Fragments {
						if frag.Text != nil && *frag.Text != "" {
							textBuf.WriteString(*frag.Text)
							ch <- streamContentMsg{content: *frag.Text}
						}
						for _, sr := range frag.StructuredResults {
							if sr.Document == nil {
								continue
							}
							src := Source{}
							if sr.Document.Title != nil {
								src.Title = *sr.Document.Title
							}
							if sr.Document.URL != nil {
								src.URL = *sr.Document.URL
							}
							if sr.Document.Datasource != nil {
								src.Datasource = *sr.Document.Datasource
							} else if sr.Document.Metadata != nil && sr.Document.Metadata.Datasource != nil {
								src.Datasource = *sr.Document.Metadata.Datasource
							}
							if !seen[src.URL] {
								seen[src.URL] = true
								sources = append(sources, src)
							}
						}
					}
				}
			}
		}
		if err := scanner.Err(); err != nil {
			parseLog.Log("scanner error after %d lines: %v", lineNum, err)
			ch <- streamCompleteMsg{err: err}
			return
		}
		if chatErr != nil {
			parseLog.Log("server reported an error in the stream: %v", chatErr)
			ch <- streamCompleteMsg{err: chatErr}
			return
		}
		parseLog.Log("stream complete: %d lines processed", lineNum)

		elapsed := time.Since(start).Round(time.Second)
		elapsedStr := fmt.Sprintf("%ds", int(elapsed.Seconds()))

		ch <- streamCompleteMsg{
			text:    textBuf.String(),
			sources: sources,
			chatID:  returnedChatID,
			elapsed: elapsedStr,
		}
	}()

	return listenStreamCh(ch)
}

// listenStreamCh returns a Cmd that blocks until the next message arrives on ch.
// The Update handler re-issues this cmd after each streamStageMsg to keep reading.
func listenStreamCh(ch <-chan tea.Msg) tea.Cmd {
	return func() tea.Msg {
		return <-ch
	}
}

// parseStageText extracts a Glean thinking stage and optional detail from an
// UPDATE message fragment. Returns ("", "") if the text is not a stage marker.
func parseStageText(text string) (stage, detail string) {
	stages := []struct {
		prefix string
		name   string
	}{
		{"**Searching:**", "Searching"},
		{"**Reading:**", "Reading"},
		{"**Writing:**", "Writing"},
	}
	for _, s := range stages {
		if strings.HasPrefix(text, s.prefix) {
			d := strings.TrimSpace(strings.TrimPrefix(text, s.prefix))
			return s.name, d
		}
	}
	lower := strings.ToLower(strings.TrimSpace(text))
	if strings.HasPrefix(lower, "summariz") {
		return "Summarizing", ""
	}
	return "", ""
}

// recalculateLayout updates widget widths and the maximum viewport height on
// terminal resize. When the conversation is active the viewport is pinned to
// maxViewportHeight; otherwise it auto-sizes to its content.
func (m *Model) recalculateLayout() {
	if m.width == 0 || m.height == 0 {
		return
	}
	m.viewport.Width = m.width
	m.textarea.SetWidth(m.width - 6)

	// Always recalculate max height on resize; if active, pin to max.
	if m.conversationActive {
		m.viewport.Height = m.maxViewportHeight()
	} else {
		m.resizeViewportToContent()
	}

	if m.renderer != nil {
		wrapWidth := m.width - 4
		if wrapWidth < 40 {
			wrapWidth = 40
		}
		if r, err := newGlamourRenderer(wrapWidth); err == nil {
			m.renderer = r
		}
	}
}

// resizeViewportToContent sets the viewport height to content size when small,
// or caps at maxVpH when the conversation fills the screen. Only called in
// the empty state (conversationActive == false).
func (m *Model) resizeViewportToContent() {
	if m.width == 0 || m.height == 0 {
		return
	}
	inputH := 3
	statusH := 1
	spacerH := 2 // top delimiter + bottom delimiter, each 1 line
	pickerH := 0
	if m.showFilePicker {
		n := len(m.filePickerItems)
		if n > 5 {
			n = 5
		}
		pickerH = n + 1
	} else if m.showSlashPicker {
		pickerH = len(m.slashCandidates)
	}
	chipH := 0
	if len(m.attachedFiles) > 0 {
		chipH = 1
	}
	maxVpH := m.height - logoHeaderLines - spacerH - inputH - statusH - pickerH - chipH
	if maxVpH < 4 {
		maxVpH = 4
	}

	// If viewport is already at max height, don't touch it — avoids oscillation.
	if m.viewport.Height >= maxVpH {
		return
	}

	content := m.renderConversation()
	contentLines := strings.Count(content, "\n") + 1
	vpH := contentLines
	if vpH > maxVpH {
		vpH = maxVpH
	}
	if vpH < 1 {
		vpH = 1
	}
	m.viewport.Height = vpH
}

// maxViewportHeight returns the maximum viewport height that fits the terminal.
func (m *Model) maxViewportHeight() int {
	if m.width == 0 || m.height == 0 {
		return 4
	}
	inputH := m.textarea.Height() + 2 // textarea rows + 2 border rows
	const (
		statusH = 1
		spacerH = 2 // top + bottom delimiters
	)
	pickerH := 0
	if m.showFilePicker {
		n := len(m.filePickerItems)
		if n > 5 {
			n = 5
		}
		pickerH = n + 1 // items + header line
	}
	chipH := 0
	if len(m.attachedFiles) > 0 {
		chipH = 1
	}
	h := m.height - logoHeaderLines - spacerH - inputH - statusH - pickerH - chipH
	if h < 4 {
		return 4
	}
	return h
}

// renderConversation rebuilds the full viewport content from session turns.
// Called on every viewport update — simpler than incremental updates.
func (m *Model) renderConversation() string {
	var sb strings.Builder
	for _, turn := range m.session.Turns {
		switch turn.Role {
		case roleUser:
			inner := styleUserLabel.Render("you") + "  " + styleUserText.Render(turn.Content)
			sb.WriteString("\n")
			sb.WriteString(styleUserMsg.Render(inner))
			sb.WriteString("\n\n")
		case roleSystem:
			sb.WriteString(styleSystem.Render("  ✓ " + turn.Content))
			sb.WriteString("\n\n")
		case roleAssistant:
			sb.WriteString(m.renderMarkdown(turn.Content))
			if len(turn.Sources) > 0 {
				sb.WriteString(styleSourceHeader.Render("Sources") + "\n")
				for i, s := range turn.Sources {
					title := s.Title
					if title == "" {
						title = s.URL
					}
					const maxTitle = 60
					if len([]rune(title)) > maxTitle {
						title = string([]rune(title)[:maxTitle-1]) + "…"
					}
					ds := s.Datasource
					if ds == "" {
						ds = defaultDatasource
					}
					sb.WriteString(styleSourceItem.Render(fmt.Sprintf("  [%d] %s — %s", i+1, ds, title)) + "\n")
				}
				sb.WriteString("\n")
			}
			// Response timing indicator — muted, below the response.
			if turn.Elapsed != "" {
				sb.WriteString(styleSourceHeader.Render("  ─── Gleaned in " + turn.Elapsed + " ───"))
				sb.WriteString("\n\n")
			}
		}
	}
	// While streaming: show spinner + current Glean stage + elapsed seconds in the
	// content area, right where the response will appear. Stages update live as
	// Glean reports them (Searching → Reading → Writing). Elapsed counts up in
	// whole seconds via the bubbles stopwatch component.
	if m.isStreaming {
		elapsed := m.stopwatch.Elapsed().Round(time.Second)
		elapsedStr := fmt.Sprintf("%ds", int(elapsed.Seconds()))

		var label string
		if m.currentStage != "" {
			if m.currentDetail != "" {
				label = m.currentStage + "  " + styleSourceHeader.Render(m.currentDetail) + "  " + styleSourceHeader.Render("·  "+elapsedStr)
			} else {
				label = m.currentStage + "  " + styleSourceHeader.Render("·  "+elapsedStr)
			}
			label = styleStatusAccent.Render(label)
		} else {
			// No stage received yet — show a default indicator so the viewport
			// is never blank between send and the first UPDATE message.
			label = styleStatusAccent.Render("Gleaning") + "  " + styleSourceHeader.Render("·  "+elapsedStr)
		}
		sb.WriteString("\n")
		sb.WriteString(m.spinner.View() + "  " + label)
		sb.WriteString("\n\n")

		if m.streamedContent != "" {
			sb.WriteString(m.renderMarkdown(m.streamedContent))
		}
	}

	if m.lastErr != nil {
		sb.WriteString("\n")
		sb.WriteString(styleError.Render("  Error: " + friendlyError(m.lastErr)))
		sb.WriteString("\n\n")
	}
	return sb.String()
}

// addTurnToConversation appends an SDK ChatMessage for multi-turn context.
func (m *Model) addTurnToConversation(turn Turn) {
	switch turn.Role {
	case roleUser:
		text := turn.Content
		m.conversationMsgs = append(m.conversationMsgs, components.ChatMessage{
			Author:      components.AuthorUser.ToPointer(),
			MessageType: components.MessageTypeContent.ToPointer(),
			Fragments:   []components.ChatMessageFragment{{Text: &text}},
		})
	case roleAssistant:
		text := turn.Content
		m.conversationMsgs = append(m.conversationMsgs, components.ChatMessage{
			Author:      components.AuthorGleanAi.ToPointer(),
			MessageType: components.MessageTypeContent.ToPointer(),
			Fragments:   []components.ChatMessageFragment{{Text: &text}},
		})
	}
}

// renderMarkdown renders text using Glamour, falling back to plain text.
func (m *Model) renderMarkdown(text string) string {
	if m.renderer == nil {
		return text + "\n"
	}
	rendered, err := m.renderer.Render(text)
	if err != nil {
		return text + "\n"
	}
	return rendered
}

// userMessages returns content of all user turns for history navigation.
func userMessages(turns []Turn) []string {
	var msgs []string
	for _, t := range turns {
		if t.Role == roleUser {
			msgs = append(msgs, t.Content)
		}
	}
	return msgs
}

// friendlyError translates low-level network errors into readable messages.
func friendlyError(err error) string {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "context deadline exceeded") || strings.Contains(msg, "Client.Timeout"):
		return "Request timed out — Glean is still thinking. Try /mode fast for quicker responses, or ask again."
	case strings.Contains(msg, "context canceled"):
		return "Request canceled."
	case strings.Contains(msg, "connection refused") || strings.Contains(msg, "no such host"):
		return "Could not reach Glean — check your network connection."
	case strings.Contains(msg, "HTTP 401") || strings.Contains(msg, "HTTP 403"):
		return "Authentication failed — run 'glean auth login' to re-authenticate."
	case strings.Contains(msg, "HTTP 429"):
		return "Rate limited — please wait a moment before sending another message."
	case strings.Contains(msg, "HTTP 5"):
		return "Glean returned a server error — please try again."
	default:
		return msg
	}
}

// updateFilePicker inspects the textarea value and opens/refreshes/closes
// the file picker based on whether a live @query is present.
func (m *Model) updateFilePicker() {
	query, ok := parseFileQuery(m.textarea.Value())
	if !ok {
		if m.showFilePicker {
			m.closePicker()
		}
		return
	}
	items := scanFiles(query)
	if len(items) == 0 {
		if m.showFilePicker {
			m.closePicker()
		}
		return
	}
	m.filePickerQuery = query
	m.filePickerItems = items
	if !m.showFilePicker {
		m.showFilePicker = true
		m.filePickerIdx = 0
		m.recalculateLayout()
	} else if m.filePickerIdx >= len(m.filePickerItems) {
		m.filePickerIdx = len(m.filePickerItems) - 1
	}
}

// closePicker hides the file picker and resets its state.
func (m *Model) closePicker() {
	m.showFilePicker = false
	m.filePickerItems = nil
	m.filePickerIdx = 0
	m.recalculateLayout()
}

// selectPickerItem handles Enter/Tab on the highlighted picker item.
// Directories drill in; files are read, attached, and @query removed from textarea.
func (m *Model) selectPickerItem() {
	if m.filePickerIdx >= len(m.filePickerItems) {
		return
	}
	selected := m.filePickerItems[m.filePickerIdx]

	// Directory — drill in by updating the textarea @path.
	if strings.HasSuffix(selected, "/") {
		current := m.textarea.Value()
		idx := strings.LastIndex(current, "@")
		if idx >= 0 {
			m.textarea.SetValue(current[:idx+1] + selected)
			m.textarea.CursorEnd()
		}
		m.updateFilePicker()
		return
	}

	// File — enforce 3-file limit.
	if len(m.attachedFiles) >= 3 {
		m.addSystemMessage("Maximum 3 files per message")
		m.closePicker()
		return
	}

	af, err := readAttachedFile(selected)
	if err != nil {
		m.addSystemMessage(fmt.Sprintf("Cannot attach %s: %s", selected, err.Error()))
		m.closePicker()
		return
	}

	m.attachedFiles = append(m.attachedFiles, af)

	// Strip @query from textarea.
	current := m.textarea.Value()
	atIdx := strings.LastIndex(current, "@")
	if atIdx >= 0 {
		m.textarea.SetValue(current[:atIdx])
		m.textarea.CursorEnd()
	}

	m.closePicker()
	m.addSystemMessage(fmt.Sprintf("📎 %s attached (%d/3)", filepath.Base(selected), len(m.attachedFiles)))
}

// newGlamourRenderer creates a glamour renderer based on the dark style, but
// with heading prefixes stripped so `### Heading` renders without literal `###`.
// The dark style intentionally keeps `##`/`###` as prefix markers; we remove them
// so headings are visually distinct via bold/color alone, matching user expectations.
func newGlamourRenderer(wrapWidth int) (*glamour.TermRenderer, error) {
	s := styles.DarkStyleConfig
	empty := ""
	s.H1.Prefix = empty
	s.H1.Suffix = empty
	s.H2.Prefix = empty
	s.H3.Prefix = empty
	s.H4.Prefix = empty
	s.H5.Prefix = empty
	s.H6.Prefix = empty
	return glamour.NewTermRenderer(
		glamour.WithStyles(s),
		glamour.WithWordWrap(wrapWidth),
	)
}
