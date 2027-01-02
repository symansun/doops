package main

import (
	"os"

	"github.com/user/doops/gateway/pkg/gatewaycmd"
)

func main() {
	gatewaycmd.Run(os.Args[1:])
}
