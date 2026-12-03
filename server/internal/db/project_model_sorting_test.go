package db

import (
	"slices"
	"testing"
	"time"
)

func TestReserveProjectModelCallPostgres(t *testing.T) {
	d := open(t)
	store := d.Projects()
	now := time.Now().UTC()
	ctx := t.Context()
	subject, err := ResolveProjectSubject("todo", "model-reservation", nil)
	if err != nil {
		t.Fatal(err)
	}
	check := func(revision string, input []ProjectModelInput, budget int, at time.Time, want []int) {
		t.Helper()
		got, err := store.ReserveProjectModelCall(ctx, revision, input, budget, at)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("reserve = %v, %v, want %v", got, err, want)
		}
	}
	x := ProjectModelInput{Subject: subject, Version: "one"}
	y := ProjectModelInput{Subject: subject, Version: "two"}
	z := ProjectModelInput{Subject: subject, Version: "three"}
	check("a", []ProjectModelInput{x, x}, 2, now, []int{0})
	check("a", []ProjectModelInput{x}, 2, now, nil)
	check("a", []ProjectModelInput{y}, 2, now, []int{0})
	check("b", []ProjectModelInput{z}, 2, now, nil)
	check("a", []ProjectModelInput{z}, 2, now.Add(time.Hour), nil)
	check("b", []ProjectModelInput{z}, 2, now.Add(time.Hour), []int{0})
}
