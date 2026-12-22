// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package repo

import "time"

// SetS3Limits shortens the waits for a server that doesn't answer. Call it
// before any test runs.
func SetS3Limits(d time.Duration) { s3CheckTimeout, s3StallLimit = d, d }
