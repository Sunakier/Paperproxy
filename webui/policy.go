package webui

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/layou233/zbproxy/v3/common/access"
)

func LoadIPPolicy(path string) (access.IPPolicy, bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return access.IPPolicy{}, false, nil
	}
	if err != nil {
		return access.IPPolicy{}, false, err
	}
	var policy access.IPPolicy
	if err = json.Unmarshal(data, &policy); err != nil {
		return access.IPPolicy{}, false, err
	}
	return policy, true, access.ValidateIPPolicy(policy)
}

func SaveIPPolicy(path string, policy access.IPPolicy) error {
	if err := access.ValidateIPPolicy(policy); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(policy, "", "    ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	temporary, err := os.CreateTemp(filepath.Dir(path), ".ip-policy-*.tmp")
	if err != nil {
		return err
	}
	temporaryName := temporary.Name()
	defer os.Remove(temporaryName)
	if _, err = temporary.Write(data); err == nil {
		err = temporary.Sync()
	}
	if closeErr := temporary.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	// Never delete an existing usable policy if replacement fails.
	return os.Rename(temporaryName, path)
}
