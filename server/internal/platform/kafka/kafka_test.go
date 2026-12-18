package kafka

import (
	"context"
	"net"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPing(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := ln.Addr().String()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	require.NoError(t, Ping(context.Background(), []string{"127.0.0.1:1", addr}))
	require.NoError(t, ln.Close())
	require.Error(t, Ping(context.Background(), []string{addr}))
	require.Error(t, Ping(context.Background(), nil))
}
