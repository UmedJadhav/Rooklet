package placement

import (
	"math"
	"testing"
	"time"
)

func TestPoliciesAndConstraints(t *testing.T) {
	now := time.Now()
	request := Request{"t", "local", "v1", 10}
	a := Candidate{ID: "a", Region: "local", Runtime: "v1", Tenant: "t", Epoch: 1, HealthyUntil: now.Add(time.Second), Active: 2, Slots: 8, MemoryAvailable: 100, MemoryPerSlot: 10}
	b := a
	b.ID = "b"
	b.Active = 1
	b.Slots = 2
	for _, test := range []struct {
		p    Policy
		want int
	}{{RoundRobin, 0}, {LeastLoaded, 1}, {CapacityAware, 0}} {
		i, e := Choose(test.p, []Candidate{a, b}, request, now, 0)
		if e != nil || i != test.want {
			t.Fatal(test, i, e)
		}
	}
	changes := []func(*Candidate){func(c *Candidate) { c.Region = "other" }, func(c *Candidate) { c.Tenant = "other" }, func(c *Candidate) { c.Runtime = "other" }, func(c *Candidate) { c.Epoch = 0 }, func(c *Candidate) { c.HealthyUntil = now }, func(c *Candidate) { c.Draining = true }, func(c *Candidate) { c.MemoryAvailable = 9 }, func(c *Candidate) { c.MemoryPerSlot = 101 }, func(c *Candidate) { c.Active = c.Slots }}
	for _, change := range changes {
		c := a
		change(&c)
		for _, policy := range []Policy{RoundRobin, LeastLoaded, CapacityAware} {
			if _, e := Choose(policy, []Candidate{c}, request, now, 0); e == nil {
				t.Fatal("ineligible", c, policy)
			}
		}
	}
	a.MemoryAvailable = 10
	i, e := Choose(CapacityAware, []Candidate{a, b}, request, now, 0)
	if e != nil || i != 1 {
		t.Fatal("memory must cap capacity", i, e)
	}
}
func BenchmarkChoose(b *testing.B) {
	now := time.Now()
	c := make([]Candidate, 64)
	for i := range c {
		c[i] = Candidate{Region: "local", Runtime: "v1", Tenant: "t", Epoch: 1, HealthyUntil: now.Add(time.Hour), Slots: 8, MemoryAvailable: 100, MemoryPerSlot: 10}
	}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_, _ = Choose(CapacityAware, c, Request{"t", "local", "v1", 10}, now, uint64(i))
	}
}

func TestCapacityArithmeticClampsBeforeConversion(t *testing.T) {
	now := time.Now()
	c := Candidate{ID: "a", Tenant: "t", Region: "local", Runtime: "v1", Epoch: 1, HealthyUntil: now.Add(time.Second), Active: 1, Slots: 3, MemoryAvailable: math.MaxInt64, MemoryPerSlot: 1}
	for _, policy := range []Policy{RoundRobin, LeastLoaded, CapacityAware} {
		if index, err := Choose(policy, []Candidate{c}, Request{Tenant: "t", Region: "local", Runtime: "v1", MemoryBytes: 1}, now, 0); err != nil || index != 0 {
			t.Fatal(policy, index, err)
		}
	}
}
