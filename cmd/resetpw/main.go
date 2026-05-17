package main

import (
	"fmt"

	"github.com/zhangtema/brainrot/internal/auth"
)

func main() {
	h, err := auth.HashPassword("12345678")
	if err != nil {
		panic(err)
	}
	fmt.Println(h)
}
