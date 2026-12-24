package frames

// smallestIntValueIndex returns the index of the smallest value in vs, the lowest
// such index when several match, or -1 when vs is empty.
func smallestIntValueIndex(vs []int) int {
	if len(vs) == 0 {
		return -1
	}
	minV := vs[0]
	minIx := 0
	for i, v := range vs {
		if v < minV {
			minV = v
			minIx = i
		}
	}
	return minIx
}
