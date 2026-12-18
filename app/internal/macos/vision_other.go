//go:build !darwin

package macos

import "errors"

// RecognizeImageText is only supported on darwin.
func RecognizeImageText(imagePath string, langs []string) (string, error) {
	return "", errors.New("macos: Vision OCR is only supported on darwin")
}

// RecognizePNGBytes is only supported on darwin.
func RecognizePNGBytes(raw []byte, langs []string) (string, error) {
	return "", errors.New("macos: Vision OCR is only supported on darwin")
}
