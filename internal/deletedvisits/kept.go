package deletedvisits

import "time"

// Kept is how long the visits of a finished profile deletion stay listed. Rows of these
// visits can come after it, for example from a server that had no database.
const Kept = 7 * 24 * time.Hour
