package main

import (
	"context"
	"errors"
	"os"

	"github.com/Yui100901/veyops/internal/release"
	"github.com/pkg/sftp"
)

// Only SFTP packets use stdout. The parent owns the authenticated SSH channel.
func switchRelease(ctx context.Context, command, root, owner, version string, expected *string) error {
	stop := context.AfterFunc(ctx, func() { os.Stdin.Close() })
	defer stop()
	client, err := sftp.NewClientPipe(os.Stdin, os.Stdout)
	if err != nil {
		return errors.New("发布目录的 SFTP 连接失败")
	}
	// The peer keeps stdin open until the command exits. Client.Close would
	// wait for that peer. Process exit closes both protocol descriptors.
	if command == "verify-release" {
		err = release.Check(client, root, owner, version, expected)
	} else {
		err = release.Activate(client, root, owner, version, expected)
	}
	if err != nil {
		var problem release.Problem
		if errors.As(err, &problem) {
			return problem
		}
		return errors.New("发布目录的 SFTP 操作失败")
	}
	return nil
}
