package engine

import (
	"context"
	"testing"
)

func BenchmarkWarmCompile(b *testing.B) {
	for _, serial := range []bool{true, false} {
		name := "bypass"
		if serial {
			name = "serialized"
		}
		b.Run(name, func(b *testing.B) {
			c := DefaultConfig()
			c.SerializeCacheHits = serial
			e, err := New(c)
			if err != nil {
				b.Fatal(err)
			}
			defer e.Close(context.Background())
			a, err := NewArtifact([]byte{0, 97, 115, 109, 1, 0, 0, 0}, 8)
			if err != nil {
				b.Fatal(err)
			}
			p, _, err := e.Compile(context.Background(), a, Pure)
			if err != nil {
				b.Fatal(err)
			}
			p.Close()
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				p, _, err := e.Compile(context.Background(), a, Pure)
				if err != nil {
					b.Fatal(err)
				}
				p.Close()
			}
		})
	}
}
