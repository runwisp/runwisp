// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import _ "embed" // for //go:embed below

// SchemaURL is where config.schema.json is published.
const SchemaURL = "https://docs.runwisp.com/config.schema.json"

// SchemaDirective opens every runwisp.toml RunWisp generates, so TOML editors
// validate it.
const SchemaDirective = "#:schema " + SchemaURL + "\n"

// Embedded so `runwisp schema` works offline. Must stay in sync with the wire
// structs.
//
//go:embed config.schema.json
var schemaJSON string

func SchemaJSON() string {
	return schemaJSON
}
