package main

import (
	"fmt"
	"os"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func main() {
	if err := pluginsdk.Serve(NewPlugin()); err != nil {
		fmt.Fprintf(os.Stderr, `{"level":"ERROR","msg":"IYUUAutoSeed exited with error","fields":{"error":%q}}`+"\n", err.Error())
		os.Exit(1)
	}
}
