//go:build !windows

package main

import "fmt"

func runShareAction(req shareRequest) int {
	fmt.Println("ERROR: share action UI is only supported on Windows")
	return 1
}

func runTrashAction(req trashRequest) int {
	fmt.Println("ERROR: trash action is only supported on Windows")
	return 1
}
