package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"

	"rooklet.local/rooklet/internal/blob"
	"rooklet.local/rooklet/internal/control"
	"rooklet.local/rooklet/internal/remote"
)

type regionConfig struct{ Name, Objects, WorkerAddress, WorkerName, Cert, Key, CA, ObjectsCA string }

func configureRegions(service *control.Service, path string) error {
	if path == "" {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	d := json.NewDecoder(io.LimitReader(f, 64<<10))
	d.DisallowUnknownFields()
	var configs []regionConfig
	if err = d.Decode(&configs); err != nil {
		return err
	}
	if d.Decode(new(any)) != io.EOF || len(configs) != 2 {
		return fmt.Errorf("exactly two regional backends required")
	}
	service.Regions = make(map[string]control.Region, 2)
	for _, c := range configs {
		if c.Name == "" || service.Regions[c.Name].Objects != nil {
			return fmt.Errorf("invalid region")
		}
		objects, e := blob.NewClient(c.Objects, os.Getenv("ROOKLET_BLOB_TOKEN"))
		if c.ObjectsCA != "" {
			u, parseErr := url.Parse(c.Objects)
			if parseErr != nil {
				return parseErr
			}
			cfg, tlsErr := remote.TLSConfig(c.Cert, c.Key, c.ObjectsCA, u.Hostname(), false)
			if tlsErr != nil {
				return tlsErr
			}
			objects, e = blob.NewTLSClient(c.Objects, os.Getenv("ROOKLET_BLOB_TOKEN"), cfg)
		}
		if e != nil {
			return e
		}
		config, e := remote.TLSConfig(c.Cert, c.Key, c.CA, c.WorkerName, false)
		if e != nil {
			return e
		}
		client := remote.Client{Address: c.WorkerAddress, TLS: config, Timeout: remote.ExecutionClientTimeout}
		service.Regions[c.Name] = control.Region{Objects: objects, Probe: client.Probe}
	}
	return nil
}
