// The counter owns its integer; callers only own request/reply values.
package main

import (
	"context"
	"fmt"
	"rooklet.local/rooklet/internal/actor"
	"time"
)

func main() {
	s, err := actor.New(actor.Config{MaxActors: 2, MaxWaiters: 4, EventCapacity: 4})
	if err != nil {
		panic(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	p, err := s.Spawn(func() actor.Behavior {
		count := 0
		return actor.ReceiveFunc(func(context.Context, any) (any, error) { count++; return count, nil })
	}, actor.Options{Mailbox: 2})
	if err != nil {
		panic(err)
	}
	for i := 0; i < 3; i++ {
		v, err := s.Ask(ctx, p, nil)
		if err != nil {
			panic(err)
		}
		fmt.Println("counter", v)
	}
	if err := s.Shutdown(ctx); err != nil {
		panic(err)
	}
	fmt.Printf("retired: %+v\n", s.Stats())
}
