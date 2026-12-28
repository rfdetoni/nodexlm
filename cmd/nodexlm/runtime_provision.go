package main

import (
	"encoding/json"
	"errors"
	"os"

	"github.com/rfdetoni/nodexlm/internal/config"
	"github.com/rfdetoni/nodexlm/internal/kittruntime"
	"github.com/rfdetoni/nodexlm/internal/llamaruntime"
	"github.com/rfdetoni/nodexlm/internal/local"
)

func runtimesCommand(args []string) error {
	if len(args) == 0 {
		return json.NewEncoder(os.Stdout).Encode(local.RuntimeRegistry())
	}
	if args[0] != "provision" {
		return errors.New("usage: nodexlm runtimes provision --engine ID")
	}
	f := fs("runtimes provision")
	id := f.String("engine", "", "runtime catalog ID")
	home := f.String("dir", config.DefaultDir(), "private NodexLM runtime directory")
	if err := f.Parse(args[1:]); err != nil {
		return err
	}
	if f.NArg() != 0 || *id == "" {
		return errors.New("specify --engine ID")
	}
	c, cancel := ctx()
	defer cancel()
	if llamaruntime.IsOCIRuntime(*id) {
		image, err := llamaruntime.EnsureOCIRuntime(c, *home, *id)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]string{"engine": *id, "image": image, "status": "installed", "kind": "oci-image"})
	}
	var binary string
	var err error
	switch *id {
	case kittruntime.Engine:
		binary, err = kittruntime.Ensure(c, *home)
	case "llama.cpp":
		binary, _, err = llamaruntime.EnsureDistributed(c, *home, "auto")
	case "trellis":
		binary, err = llamaruntime.EnsureTrellis(c, *home, "cpu")
	case "mistralrs":
		binary, _, err = llamaruntime.EnsureMistralRS(c, *home, false)
	case "lmstudio":
		binary, err = llamaruntime.EnsureLMStudio(c, *home)
	default:
		binary, err = llamaruntime.EnsureOptionalRuntime(c, *home, *id)
	}
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(map[string]string{"engine": *id, "binary": binary, "status": "installed"})
}
