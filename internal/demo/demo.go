// Package demo holds a small process-cooling-water model for trying the engine: one supply
// header, two branch junctions joined by a loop, and two zones of equipment. All figures are
// made up.
package demo

import (
	"github.com/snclabs/plant-flow/internal/engine"
	"github.com/snclabs/plant-flow/internal/model"
)

// Load puts the demo model into a database: one topology change (version T1) and one batch of
// readings stamped nowMillis (version V1 in an empty database). It returns the error of the
// database if either is refused.
func Load(db *engine.DB, nowMillis int64) error {
	ops := []model.Op{
		model.AddAsset("PCW-SUPPLY", model.Supply, "", 400),
		model.AddAsset("BRANCH-A", model.Junction, "", 0),
		model.AddAsset("BRANCH-B", model.Junction, "", 0),
		model.AddAsset("EQ-X", model.Equipment, "zone_A", 0),
		model.AddAsset("EQ-Y", model.Equipment, "zone_A", 0),
		model.AddAsset("EQ-Z", model.Equipment, "zone_A", 0),
		model.AddAsset("EQ-P", model.Equipment, "zone_B", 0),
		model.AddAsset("EQ-Q", model.Equipment, "zone_B", 0),
		model.AddLink("MAIN-A", "PCW-SUPPLY", "BRANCH-A", false, true, 40),
		model.AddLink("MAIN-B", "PCW-SUPPLY", "BRANCH-B", false, true, 40),
		model.AddLink("LOOP-AB", "BRANCH-A", "BRANCH-B", false, true, 15),
		model.AddLink("A-X", "BRANCH-A", "EQ-X", true, true, 10),
		model.AddLink("A-Y", "BRANCH-A", "EQ-Y", true, true, 10),
		model.AddLink("A-Z", "BRANCH-A", "EQ-Z", true, true, 10),
		model.AddLink("B-P", "BRANCH-B", "EQ-P", true, true, 10),
		model.AddLink("B-Q", "BRANCH-B", "EQ-Q", true, true, 10),
	}
	if _, err := db.ApplyTopology(ops); err != nil {
		return err
	}
	events := []engine.SensorEvent{
		engine.NewEvent("demo-1", "EQ-X", "demand", nowMillis, 100, "L/min"),
		engine.NewEvent("demo-2", "EQ-Y", "demand", nowMillis, 50, "L/min"),
		engine.NewEvent("demo-3", "EQ-Z", "demand", nowMillis, 40, "L/min"),
		engine.NewEvent("demo-4", "EQ-P", "demand", nowMillis, 70, "L/min"),
		engine.NewEvent("demo-5", "EQ-Q", "demand", nowMillis, 30, "L/min"),
		engine.NewEvent("demo-6", "EQ-X", "temperature", nowMillis, 21.5, "degC"),
		engine.NewEvent("demo-7", "EQ-Y", "temperature", nowMillis, 22.0, "degC"),
		engine.NewEvent("demo-8", "EQ-Z", "temperature", nowMillis, 23.5, "degC"),
	}
	_, err := db.Ingest(events)
	return err
}

// Script holds the statements of the design document, against the demo model.
const Script = "TRACE CONNECTIONS FROM 'zone_A' AS OF VERSION 1;\n" +
	"SELECT AGG_ZONE('zone_A', 'cooling_demand') AT VERSION 1;\n" +
	"FORK SCENARIO 'plan_A' FROM VERSION 1;\n" +
	"PATCH SCENARIO 'plan_A' SET virtual_demand = :approved_input;\n" +
	"SOLVE SCENARIO 'plan_A' USING validated_model;\n" +
	"SELECT AGG_ZONE('zone_A', 'cooling_demand') IN SCENARIO 'plan_A';\n" +
	"COMPARE SCENARIO 'plan_A' WITH BASE;\n" +
	"EXPLAIN LOCALITY AGG_ZONE('zone_A', 'cooling_demand');\n"
