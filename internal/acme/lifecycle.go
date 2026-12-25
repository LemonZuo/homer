package acme

import (
	"context"
	"fmt"
)

// beginOp 在操作真正开始前登记，返回收尾函数；进程退出中返回 false。
// 收到 false 时必须直接返回、不改任务状态：任务留在 pending / retrying，
// 由下次启动的 RecoverInterruptedTasks 与重试 cron 接手。
func (s *Service) beginOp() (func(), bool) {
	s.lifeMu.Lock()
	defer s.lifeMu.Unlock()
	if s.closing {
		return nil, false
	}
	s.ops.Add(1)
	return s.ops.Done, true
}

// Shutdown 不再开始新的签发 / 部署 / 吊销，并等待进行中的操作（含其失败告警）收尾，直到 ctx 结束。
func (s *Service) Shutdown(ctx context.Context) error {
	s.lifeMu.Lock()
	s.closing = true
	s.lifeMu.Unlock()

	done := make(chan struct{})
	go func() {
		s.ops.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("仍有证书操作未结束，下次启动时恢复：%w", ctx.Err())
	}
}
