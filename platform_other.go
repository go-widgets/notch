//go:build !darwin

package notch

// platformHasNotch: there is no notchd outside macOS.
const platformHasNotch = false
