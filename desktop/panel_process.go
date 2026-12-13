package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"time"

	"github.com/egoist/mygo"
)

const (
	panelExitQuit = 10
	// panelQuitGrace is how long the tray process waits for the panel to exit
	// on its own. After it only asks the user; it never kills the panel itself.
	panelQuitGrace    = 30 * time.Second
	panelQuitDeclined = `{"event":"quit-declined"}`
)

type panelStart struct {
	URL, Token, ThemePath, Route string
	TrayCreated                  bool
}

type panelCommand struct {
	Action  string
	Route   string
	Enabled bool
}

type panelProcess struct {
	cmd     *exec.Cmd
	input   io.WriteCloser
	outbox  chan panelCommand
	done    chan struct{}
	waitErr error // read only after done is closed
}

func startPanel(start panelStart, host *panelHost) (*panelProcess, error) {
	binary, err := os.Executable()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(binary, "--internal-panel")
	cmd.Stderr = os.Stderr
	input, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		input.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		input.Close()
		return nil, err
	}
	p := &panelProcess{cmd: cmd, input: input, outbox: make(chan panelCommand, 16), done: make(chan struct{})}
	go func() {
		// Wait must not run before the output pipe is drained.
		scanner := bufio.NewScanner(output)
		for scanner.Scan() {
			if scanner.Text() == panelQuitDeclined {
				mygo.RunOnMain(func() { host.declined(p) })
			}
		}
		output.Close()
		p.waitErr = cmd.Wait()
		close(p.done)
	}()
	go func() {
		defer input.Close()
		encoder := json.NewEncoder(input) // the desktop session never appears in argv or the environment
		if encoder.Encode(start) != nil {
			return
		}
		for {
			select {
			case <-p.done:
				return
			case command := <-p.outbox:
				if encoder.Encode(command) != nil {
					return
				}
			}
		}
	}()
	return p, nil
}

func (p *panelProcess) send(command panelCommand) bool {
	select {
	case <-p.done:
		return false
	default:
	}
	select {
	case p.outbox <- command:
		return true
	default:
		return false
	}
}

// Lifecycle callbacks and open/notify run on the MyGo main thread. stop runs
// after the event loop, before the proxy manager is stopped.
type panelHost struct {
	start       panelStart
	current     *panelProcess
	stopping    bool
	quitPending bool // the user asked to quit and the panel has not declined
	quitGen     uint64
	asking      bool
}

func (h *panelHost) open(route string) {
	if h.stopping || h.start.URL == "" {
		return
	}
	if p := h.current; p != nil {
		select {
		case <-p.done:
			h.exited(p)
			if h.stopping {
				return
			}
		default:
			if p.send(panelCommand{Action: "open", Route: route}) {
				return
			}
			// 面板已无法接收指令：结束它并重新启动。
			log.Print("面板进程无响应，重新启动")
			h.current = nil
			_ = p.cmd.Process.Kill()
		}
	}
	start := h.start
	start.Route = route
	p, err := startPanel(start, h)
	if err != nil {
		h.showError("无法启动面板", err)
		return
	}
	h.current = p
	go func() {
		<-p.done
		mygo.RunOnMain(func() { h.exited(p) })
	}()
}

func (h *panelHost) notifyTun(enabled bool) {
	if h.current != nil {
		h.current.send(panelCommand{Action: "tun", Enabled: enabled})
	}
}

// declined reports that the user chose to keep editing after a quit request.
func (h *panelHost) declined(p *panelProcess) {
	if h.current == p && h.quitPending {
		h.quitPending = false
		h.quitGen++
	}
}

func (h *panelHost) exited(p *panelProcess) {
	if h.current != p {
		return
	}
	h.current = nil
	if h.stopping {
		return
	}
	code := p.cmd.ProcessState.ExitCode()
	if h.quitPending || code == panelExitQuit {
		// 用户已要求退出，面板也已结束：整个应用随之退出。
		h.stopping = true
		mygo.App.Quit()
		return
	}
	if code != 0 {
		err := p.waitErr
		if err == nil {
			err = fmt.Errorf("退出码 %d", code)
		}
		h.showError("面板进程意外退出，代理内核和管理器仍在运行", err)
	}
}

func (h *panelHost) showError(message string, err error) {
	log.Printf("%s: %v", message, err)
	go func() {
		_, _ = mygo.Dialog.Message(mygo.MessageOptions{Title: appName, Type: mygo.MessageError, Message: message, Detail: err.Error()})
	}()
}

func (h *panelHost) beforeQuit(event *mygo.QuitEvent) {
	p := h.current
	if p == nil || event.SessionEnding {
		h.stopping = true
		if p != nil {
			_ = p.input.Close()
		}
		return
	}
	select {
	case <-p.done:
		h.stopping = true
		return
	default:
	}
	if !p.send(panelCommand{Action: "quit"}) {
		// 面板已无法接收指令：本次退出继续，面板由 stop 结束。
		h.stopping = true
		return
	}
	event.PreventDefault()
	h.quitPending = true
	h.quitGen++
	generation := h.quitGen
	time.AfterFunc(panelQuitGrace, func() {
		mygo.RunOnMain(func() {
			if h.quitGen != generation || h.current != p || h.stopping || h.asking {
				return
			}
			h.asking = true
			go func() {
				result, err := mygo.Dialog.Message(mygo.MessageOptions{
					Title: appName, Type: mygo.MessageWarning, Message: "面板还没有退出。",
					Detail:  "如果面板正在等待确认，请先在面板中处理。强制结束面板并退出应用会停止代理内核和管理器。",
					Buttons: []string{"取消", "强制退出"}, DefaultButton: 0, CancelButton: 0, DestructiveButtons: []int{1},
				})
				mygo.RunOnMain(func() {
					h.asking = false
					if err != nil || result.Button != 1 || h.current != p || h.stopping {
						return
					}
					h.stopping = true
					h.current = nil
					_ = p.cmd.Process.Kill()
					mygo.App.Quit()
				})
			}()
		})
	})
}

func (h *panelHost) stop() {
	if p := h.current; p != nil {
		_ = p.input.Close()
		timer := time.NewTimer(5 * time.Second)
		defer timer.Stop()
		select {
		case <-p.done:
		case <-timer.C:
			_ = p.cmd.Process.Kill()
			<-p.done
		}
	}
}
