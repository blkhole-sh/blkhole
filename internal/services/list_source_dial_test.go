package services

import (
	"context"
	"net"
	"net/netip"
	"testing"
	"testing/synctest"
	"time"
)

func TestDialListHostFallsBackAfterStalledAddress(t *testing.T) {
	for _, tc := range []struct {
		name           string
		parentDeadline bool
		requestBudget  time.Duration
	}{
		{"transport without deadline", false, 30 * time.Second},
		{"shorter parent deadline", true, 4 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx := t.Context()
				requestDeadline := time.Now().Add(tc.requestBudget)
				if tc.parentDeadline {
					var cancel context.CancelFunc
					ctx, cancel = context.WithDeadline(ctx, requestDeadline)
					defer cancel()
				}

				ips := []netip.Addr{netip.MustParseAddr("2606:4700:4700::1111"), netip.MustParseAddr("1.1.1.1")}
				lookups, attempts := 0, 0
				lookup := func(_ context.Context, network, host string) ([]netip.Addr, error) {
					lookups++
					if lookups != 1 || network != "ip" || host != "source.test" {
						t.Fatalf("unexpected lookup %d: %s %s", lookups, network, host)
					}
					time.Sleep(time.Second) // DNS also spends part of the budget.
					return ips, nil
				}
				client, server := net.Pipe()
				defer client.Close()
				defer server.Close()
				dial := func(ctx context.Context, network, address string) (net.Conn, error) {
					if attempts >= len(ips) || network != "tcp" || address != net.JoinHostPort(ips[attempts].String(), "443") {
						t.Fatalf("unexpected dial %d: %s %s", attempts+1, network, address)
					}
					attempts++
					if attempts == 1 {
						if deadline, ok := ctx.Deadline(); !ok || !deadline.Before(requestDeadline) {
							t.Fatal("first dial has no time limit before the request expires")
						}
						<-ctx.Done()
						return nil, ctx.Err()
					}
					// The second address needs a little time to connect as well.
					time.Sleep(time.Second)
					if err := ctx.Err(); err != nil {
						return nil, err
					}
					return client, nil
				}
				conn, err := dialListHostWith(ctx, "tcp", "source.test:443", lookup, dial)
				if err != nil || conn != client || attempts != 2 || !time.Now().Before(requestDeadline) {
					t.Fatalf("fallback: attempts=%d, remaining=%v, conn=%v, err=%v", attempts, time.Until(requestDeadline), conn, err)
				}
			})
		})
	}
}
