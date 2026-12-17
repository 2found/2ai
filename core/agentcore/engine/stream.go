package engine

import "errors"

// errNoStream rejects a run with neither a stream function nor a request
// admission hook. The text is Pi's; there is no process-wide default stream.
var errNoStream = errors.New("No default stream function configured. Pass streamFn explicitly or call setDefaultStreamFn().")
