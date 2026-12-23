// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package configedit

import (
	"fmt"
	"os"
)

// WriteNew creates path, refusing to overwrite an existing file. It goes through
// a Txn so a scaffold is never left half-written.
func WriteNew(path, contents string) error {
	if _, err := os.Stat(path); err == nil {
		return fmt.Errorf("%s already exists", path)
	}
	txn := New()
	txn.Write(path, []byte(contents), DefaultPerm)
	return txn.Apply(nil)
}
