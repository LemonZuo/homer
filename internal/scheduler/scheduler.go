// Package scheduler 在主进程内启动 cron 调度，集中管理所有后台周期任务。
// 单 binary 部署，不引入额外组件。除调度外还记录每个任务的执行历史，
// 供任务面板展示与手动触发。
package scheduler

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/LemonZuo/homer/internal/logx"
	"github.com/LemonZuo/homer/internal/modulecontrol"
	"github.com/robfig/cron/v3"
)

// 每个任务在内存里保留最近 N 次执行记录，单进程够用，重启即清空。
const historySize = 10

// ErrSkipped 由任务包装层(如维护窗口)返回,告诉 scheduler「本轮主动跳过」。
// 跳过既不算成功也不算失败:不重置 consec 失败计数,不递增,不写 Observer,不告警。
// 跳过仍记入 history 与 last,便于 UI 展示「这一槽位被刻意跳过了」。
// 包装时可用 fmt.Errorf("%w: <reason>", ErrSkipped) 附原因,日志会展示。
var ErrSkipped = errors.New("scheduler: run skipped")

// Run 一次执行的结果。
// Skipped=true 时 OK=true、Err 是跳过原因(用于日志/面板),consec 不动。
type Run struct {
	Start   time.Time `json:"start"`
	End     time.Time `json:"end"`
	OK      bool      `json:"ok"`
	Skipped bool      `json:"skipped,omitempty"`
	Err     string    `json:"err,omitempty"`
	Trigger string    `json:"trigger"` // cron | manual
}

// Observer 接收每次执行结果（用于持久化）与达到阈值的失败告警。
// 解耦在 scheduler 之外实现（依赖 DB / notify），scheduler 本身保持零外部依赖。
type Observer interface {
	Record(name string, r Run, consecFails int)
	Alert(name string, r Run, consecFails int)
}

type job struct {
	name string
	spec string
	fn   func(trigger string) error

	entryID cron.EntryID

	mu      sync.Mutex
	running bool
	last    *Run
	history []Run
	consec  int // 连续失败次数，成功清零
}

type Scheduler struct {
	c     *cron.Cron
	mu    sync.RWMutex
	jobs  map[string]*job
	order []string

	obs           Observer
	failThreshold int
	modules       *modulecontrol.Manager

	manual sync.WaitGroup // 手动触发的执行不归 cron 管，退出时单独等
}

// SetModules 在 Start 前注入；业务任务的定时与手动触发共用同一个开关。
func (s *Scheduler) SetModules(m *modulecontrol.Manager) { s.modules = m }

// New 创建调度器；启用秒级精度（cron 表达式 6 段：秒 分 时 日 月 周）。
func New() *Scheduler {
	return &Scheduler{
		c:             cron.New(cron.WithSeconds()),
		jobs:          make(map[string]*job),
		failThreshold: 1,
	}
}

// SetObserver 注入结果持久化 + 告警观察者；failThreshold 为「连续失败达 N 次才告警」，
// <1 视为 1（每次失败都告警）。须在 Start 前调用。
func (s *Scheduler) SetObserver(obs Observer, failThreshold int) {
	if failThreshold < 1 {
		failThreshold = 1
	}
	s.mu.Lock()
	s.obs = obs
	s.failThreshold = failThreshold
	s.mu.Unlock()
}

// Seed 用持久化的上次状态预热内存（重启后面板/healthz 仍可见）。须在 Start 前调用。
func (s *Scheduler) Seed(name string, last *Run, consec int) {
	s.mu.RLock()
	j, ok := s.jobs[name]
	s.mu.RUnlock()
	if !ok {
		return
	}
	j.mu.Lock()
	j.last = last
	j.consec = consec
	j.mu.Unlock()
}

// Register 添加一个任务。spec 为空时不进 cron，但仍登记为「仅手动」任务，
// 可在面板里点「立即执行」。fn 返回 error 作为该次执行的结果摘要；
// fn 内 panic 不会扩散到调度器，仅记录为失败。
func (s *Scheduler) Register(name, spec string, fn func() error) error {
	return s.RegisterWithTrigger(name, spec, func(string) error { return fn() })
}

// RegisterWithTrigger 与 Register 相同，但 fn 可以区分触发来源(cron/manual)。
// 只有需要按触发来源改变行为的任务才使用它。
func (s *Scheduler) RegisterWithTrigger(name, spec string, fn func(trigger string) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, dup := s.jobs[name]; dup {
		return fmt.Errorf("duplicate scheduler job: %s", name)
	}
	j := &job{name: name, spec: spec, fn: fn}
	if spec != "" {
		id, err := s.c.AddFunc(spec, func() { s.run(j, "cron") })
		if err != nil {
			return err
		}
		j.entryID = id
		logx.Info("scheduler job registered", "job", name, "spec", spec)
	} else {
		logx.Info("scheduler job manual-only", "job", name)
	}
	s.jobs[name] = j
	s.order = append(s.order, name)
	return nil
}

func (s *Scheduler) run(j *job, trigger string) {
	module := modulecontrol.JobModule(j.name)
	var ticket modulecontrol.Ticket
	if module != "" {
		var err error
		ticket, err = s.modules.Ticket(module)
		if err != nil {
			return
		}
	}
	s.runWithTicket(j, trigger, ticket)
}

func (s *Scheduler) runWithTicket(j *job, trigger string, ticket modulecontrol.Ticket) {
	module := modulecontrol.JobModule(j.name)
	finish, err := ticket.Begin()
	if err != nil {
		return
	} // 暂停不覆盖上次执行结果或失败计数。
	defer finish()
	j.mu.Lock()
	if j.running {
		j.mu.Unlock()
		logx.Warn("scheduler job skipped: already running", "job", j.name, "trigger", trigger)
		return
	}
	j.running = true
	j.mu.Unlock()

	start := time.Now()
	var runErr error
	func() {
		defer func() {
			if r := recover(); r != nil {
				runErr = fmt.Errorf("panic: %v", r)
				logx.Error("scheduler job panic", "job", j.name, "panic", r)
			}
		}()
		logx.Info("scheduler job tick", "job", j.name, "trigger", trigger)
		runErr = j.fn(trigger)
	}()

	skipped := errors.Is(runErr, ErrSkipped) || errors.Is(runErr, modulecontrol.ErrDisabled)
	rec := Run{Start: start, End: time.Now(), Trigger: trigger}
	switch {
	case skipped:
		rec.OK = true
		rec.Skipped = true
		if runErr != nil {
			rec.Err = runErr.Error()
		}
		logx.Info("scheduler job skipped", "job", j.name, "trigger", trigger,
			"elapsed", time.Since(start).Round(time.Millisecond).String(),
			"reason", rec.Err)
	case runErr != nil:
		rec.Err = runErr.Error()
		logx.Error("scheduler job failed", "job", j.name, "trigger", trigger,
			"elapsed", time.Since(start).Round(time.Millisecond).String(), "err", runErr)
	default:
		rec.OK = true
		logx.Info("scheduler job done", "job", j.name, "trigger", trigger,
			"elapsed", time.Since(start).Round(time.Millisecond).String())
	}
	j.mu.Lock()
	j.running = false
	j.last = &rec
	if !skipped {
		if rec.OK {
			j.consec = 0
		} else {
			j.consec++
		}
	}
	consec := j.consec
	j.history = append(j.history, rec)
	if len(j.history) > historySize {
		j.history = j.history[len(j.history)-historySize:]
	}
	j.mu.Unlock()

	if skipped {
		return
	}
	s.mu.RLock()
	obs, threshold := s.obs, s.failThreshold
	s.mu.RUnlock()
	if obs != nil {
		obs.Record(j.name, rec, consec)
		if !rec.OK && consec >= threshold && ticket.Valid() && (module == "" || s.modules.Enabled(module)) {
			obs.Alert(j.name, rec, consec)
		}
	}
}

// Trigger 立即手动执行一次（异步）；任务不存在或正在执行时返回错误。
func (s *Scheduler) Trigger(name string) error {
	var ticket modulecontrol.Ticket
	if module := modulecontrol.JobModule(name); module != "" {
		var err error
		ticket, err = s.modules.Ticket(module)
		if err != nil {
			return err
		}
	}
	s.mu.RLock()
	j, ok := s.jobs[name]
	s.mu.RUnlock()
	if !ok {
		return errors.New("任务不存在")
	}
	j.mu.Lock()
	if j.running {
		j.mu.Unlock()
		return errors.New("任务正在执行中")
	}
	j.mu.Unlock()
	s.manual.Go(func() { s.runWithTicket(j, "manual", ticket) })
	return nil
}

// JobView 面板用的任务视图，历史按时间倒序（最近在前）。
type JobView struct {
	Module      string     `json:"module,omitempty"`
	Paused      bool       `json:"paused"`
	Name        string     `json:"name"`
	Spec        string     `json:"spec"`
	ManualOnly  bool       `json:"manual_only"`
	Next        *time.Time `json:"next,omitempty"`
	Running     bool       `json:"running"`
	Last        *Run       `json:"last,omitempty"`
	ConsecFails int        `json:"consec_fails"`
	History     []Run      `json:"history"`
}

func (s *Scheduler) Jobs() []JobView {
	s.mu.RLock()
	defer s.mu.RUnlock()
	views := make([]JobView, 0, len(s.order))
	for _, name := range s.order {
		j := s.jobs[name]
		j.mu.Lock()
		v := JobView{
			Name:        j.name,
			Spec:        j.spec,
			ManualOnly:  j.spec == "",
			Running:     j.running,
			Last:        j.last,
			ConsecFails: j.consec,
		}
		v.Module = modulecontrol.JobModule(j.name)
		v.Paused = v.Module != "" && !s.modules.Enabled(v.Module)
		// 倒序拷贝，避免把内部 slice 暴露出去
		v.History = make([]Run, 0, len(j.history))
		for i := len(j.history) - 1; i >= 0; i-- {
			v.History = append(v.History, j.history[i])
		}
		if j.entryID != 0 && !v.Paused {
			if e := s.c.Entry(j.entryID); !e.Next.IsZero() {
				n := e.Next
				v.Next = &n
			}
		}
		j.mu.Unlock()
		views = append(views, v)
	}
	return views
}

func (s *Scheduler) Start() { s.c.Start() }

// Shutdown 不再触发新任务，并等待执行中的任务（cron 与手动）收尾，直到 ctx 结束。
func (s *Scheduler) Shutdown(ctx context.Context) error {
	cronDone := s.c.Stop().Done()
	manualDone := make(chan struct{})
	go func() {
		s.manual.Wait()
		close(manualDone)
	}()
	for _, done := range []<-chan struct{}{cronDone, manualDone} {
		select {
		case <-done:
		case <-ctx.Done():
			return fmt.Errorf("仍有调度任务未结束：%w", ctx.Err())
		}
	}
	return nil
}
