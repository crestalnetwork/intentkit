package vectorindex

// Split exposes the splitter to the external tests.
var Split = split

// SetBudget overrides the storage budget of an open index.
func (ix *Index) SetBudget(n int) { ix.budget = n }
