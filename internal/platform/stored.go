// SPDX-License-Identifier: Apache-2.0

package platform

import (
	"encoding/json"
	"fmt"
)

// DecodeStored unmarshals a JSON value read back from storage into dst. The
// decode error is replaced by fixed text naming what was being read: a
// json.Unmarshal error can echo a byte or a value from the stored data, and
// errors from stored data reach trace spans. Callers choose what (for example
// "sqlite: user learning steps") and must not put stored values in it.
func DecodeStored(raw []byte, what string, dst any) error {
	if err := json.Unmarshal(raw, dst); err != nil {
		return fmt.Errorf("%s: stored value is not valid", what)
	}
	return nil
}
