package actor

import (
	"context"
	"testing"
)

func BenchmarkMailboxAsk(b *testing.B) {
	s, e := New(Config{MaxActors: 1, MaxWaiters: 8, EventCapacity: 8})
	if e != nil {
		b.Fatal(e)
	}
	defer s.Shutdown(context.Background())
	p, e := s.Spawn(func() Behavior { return ReceiveFunc(func(context.Context, any) (any, error) { return nil, nil }) }, Options{Mailbox: 8})
	if e != nil {
		b.Fatal(e)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, e = s.Ask(context.Background(), p, nil); e != nil {
			b.Fatal(e)
		}
	}
}
func BenchmarkDirectReceive(b *testing.B) {
	f := ReceiveFunc(func(context.Context, any) (any, error) { return nil, nil })
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_, _ = f.Receive(context.Background(), nil)
	}
}
