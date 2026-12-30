// Пакет command запускает внешние команды движка с общей отменой дочерних процессов.
package command

import (
	"context"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// Git запускает отдельные процессы для SSH, HTTPS и хуков. Остановка только
// родителя оставляла транспорт работать после тайм-аута или SIGTERM сервиса.
func New(ctx context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM); err != syscall.ESRCH {
			return err
		}
		return os.ErrProcessDone
	}
	cmd.WaitDelay = 2 * time.Second
	return cmd
}
