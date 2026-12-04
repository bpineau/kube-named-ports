package main

import (
	"fmt"
	"os"

	"github.com/bpineau/kube-named-ports/cmd"
	ctrl "sigs.k8s.io/controller-runtime"
)

func main() {
	if err := cmd.Execute(ctrl.SetupSignalHandler()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
