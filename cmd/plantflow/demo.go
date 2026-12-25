package main

import (
	"fmt"
	"strings"

	"github.com/snclabs/plant-flow/internal/demo"
	"github.com/snclabs/plant-flow/internal/engine"
	"github.com/snclabs/plant-flow/internal/pql"
)

// demo loads the demo model into a database in memory and runs the statements of the design
// document, printing each statement and its result.
func (p *program) demo() (code int, err error) {
	db, err := engine.Open(engine.NewConfig())
	if err != nil {
		return 0, err
	}
	defer func() {
		if cerr := db.Close(); err == nil {
			err = cerr
		}
	}()
	if err := demo.Load(db, p.now()); err != nil {
		return 0, err
	}
	params := map[string]any{"approved_input": map[string]any{"EQ-X": 110.0}}
	statements, err := pql.Parse(demo.Script)
	if err != nil {
		return 0, err
	}
	lines := strings.Split(demo.Script, "\n")
	for i, st := range statements {
		r, err := pql.Execute(db, st, params)
		if err != nil {
			return 0, err
		}
		// The result writes itself, with its fields in the order of the engine.
		text, err := r.MarshalJSON()
		if err != nil {
			return 0, err
		}
		fmt.Fprintln(p.stdout, "-- "+lines[i])
		fmt.Fprintln(p.stdout, string(text))
	}
	return exitOK, nil
}
