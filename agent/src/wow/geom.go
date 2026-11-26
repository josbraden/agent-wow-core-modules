// Code synced from shared/src/wow by scripts/sync.sh. DO NOT EDIT.

package wow

import "math"

// Vec3 is a world position in yards. +X is north; orientation 0 faces +X and
// increases counterclockwise.
type Vec3 struct{ X, Y, Z float32 }

// Dist returns the 3D distance to b.
func (a Vec3) Dist(b Vec3) float32 {
	dx, dy, dz := float64(b.X-a.X), float64(b.Y-a.Y), float64(b.Z-a.Z)
	return float32(math.Sqrt(dx*dx + dy*dy + dz*dz))
}

// Dist2D returns the horizontal distance to b.
func (a Vec3) Dist2D(b Vec3) float32 {
	dx, dy := float64(b.X-a.X), float64(b.Y-a.Y)
	return float32(math.Sqrt(dx*dx + dy*dy))
}

// Angle returns the orientation facing b from a, in [0, 2π).
func (a Vec3) Angle(b Vec3) float32 {
	return NormalizeAngle(float32(math.Atan2(float64(b.Y-a.Y), float64(b.X-a.X))))
}

// Lerp interpolates toward b by t.
func (a Vec3) Lerp(b Vec3, t float32) Vec3 {
	return Vec3{a.X + (b.X-a.X)*t, a.Y + (b.Y-a.Y)*t, a.Z + (b.Z-a.Z)*t}
}

// Toward moves step yards horizontally toward b, interpolating height.
func (a Vec3) Toward(b Vec3, step float32) Vec3 {
	d := a.Dist2D(b)
	if d <= step || d == 0 {
		return b
	}
	return a.Lerp(b, step/d)
}

// Valid reports whether every coordinate is finite and inside world bounds.
func (a Vec3) Valid() bool {
	for _, v := range [3]float32{a.X, a.Y, a.Z} {
		f := float64(v)
		if math.IsNaN(f) || math.IsInf(f, 0) || math.Abs(f) > 20000 {
			return false
		}
	}
	return true
}

// NormalizeAngle maps o into [0, 2π).
func NormalizeAngle(o float32) float32 {
	x := math.Mod(float64(o), 2*math.Pi)
	if x < 0 {
		x += 2 * math.Pi
	}
	return float32(x)
}
