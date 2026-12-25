// Package engine is the database: committed topology and sensor state, versioned snapshots, the
// memory layout they are stored in, the ingest of readings and the recovery of a data
// directory.
//
// The database only reads from the plant: it ingests readings and connection changes and
// answers analyses. It has no path that writes a command to a control system.
package engine
