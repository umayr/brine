package coordination

import "os"

// Sync makes what was written to a file or directory durable. It is a variable
// only so that a test which writes state thousands of times need not flush the
// disk each time.
var Sync = (*os.File).Sync
