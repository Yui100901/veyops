package transport

import (
	"bufio"
	"context"
	"errors"
	"io"
)

var ErrImageLock = errors.New("未取得服务器镜像操作锁")
var ErrImageLockLost = errors.New("镜像锁连接中断，请核对远端状态")

// Use the same remote flock as the artifact publisher. Loss of its SSH session
// cancels outstanding daemon requests before any further action can start.
func WithImageLock(ctx context.Context, ssh *SSHClient, work func(context.Context) error) error {
	s, err := ssh.NewSession()
	if err != nil {
		return err
	}
	defer s.Close()
	in, err := s.StdinPipe()
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := s.StdoutPipe()
	if err != nil {
		return err
	}
	const command = `bash -eu -c 'lock="$HOME/.veyops/artifacts"; [[ "$(realpath -m -- "$lock")" == "$lock" ]]; mkdir -p -- "$lock"; exec 9<"$lock"; flock -x 9; echo VEYOPS_IMAGE_LOCKED; read -r done; [[ "$done" == release ]]'`
	if err = s.Start(command); err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, func() { s.Close() })
	defer stop()
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil || line != "VEYOPS_IMAGE_LOCKED\n" {
		return ErrImageLock
	}
	active, cancel := context.WithCancel(ctx)
	defer cancel()
	exited := make(chan error, 1)
	go func() { err := s.Wait(); cancel(); exited <- err }()
	err = work(active)
	_, _ = io.WriteString(in, "release\n")
	in.Close()
	wait := <-exited
	if err != nil {
		return err
	}
	if wait != nil {
		return ErrImageLockLost
	}
	return nil
}
