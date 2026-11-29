package tracelog

import "os"

func readFile(path string) (string, error) {
	body, err := os.ReadFile(path)
	return string(body), err
}
