// Package controller collects named port declarations from Services across a cluster.
package controller

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/json"
)

const (
	portMap   = "kube-named-ports.io/port-map"
	portName  = "kube-named-ports.io/port-name"
	portValue = "kube-named-ports.io/port-value"
)

func declaredPorts(annotations map[string]string) (map[string]int64, error) {
	ports := make(map[string]int64)
	if raw, ok := annotations[portMap]; ok {
		duplicates, err := json.UnmarshalStrict([]byte(raw), &ports, json.DisallowDuplicateFields)
		if err == nil {
			err = errors.Join(duplicates...)
		}
		if err != nil {
			return nil, fmt.Errorf("invalid port-map: %w", err)
		}
		if ports == nil {
			return nil, errors.New("port-map must be a JSON object")
		}
	}
	name, hasName := annotations[portName]
	value, hasValue := annotations[portValue]
	if hasName != hasValue {
		return nil, errors.New("set both port-name and port-value")
	}
	if hasName {
		n, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid port-value: %w", err)
		}
		ports[name] = n
	}
	for name, n := range ports {
		if errs := validation.IsDNS1035Label(name); len(errs) > 0 {
			return nil, fmt.Errorf("invalid port name %q: %s", name, strings.Join(errs, ", "))
		}
		if n < 1 || n > 65535 {
			return nil, fmt.Errorf("port %q is %d, outside the range 1 to 65535", name, n)
		}
	}
	return ports, nil
}

func desiredPorts(services []corev1.Service, log logr.Logger) map[string]int64 {
	ports := make(map[string]int64)
	conflicts := make(map[string]bool)
	for i := range services {
		svc := &services[i]
		if !svc.DeletionTimestamp.IsZero() {
			continue
		}
		declared, err := declaredPorts(svc.Annotations)
		if err != nil {
			log.Error(err, "Skipping Service with invalid port annotations", "service", client.ObjectKeyFromObject(svc))
			continue
		}
		for name, port := range declared {
			if prev, ok := ports[name]; ok && prev != port {
				if !conflicts[name] {
					log.Info("Services declare different numbers for the same port name", "name", name, "port", prev, "otherPort", port, "service", client.ObjectKeyFromObject(svc))
					conflicts[name] = true
				}
			} else {
				ports[name] = port
			}
		}
	}
	for name := range conflicts {
		delete(ports, name)
	}
	return ports
}

func annotated(obj client.Object) bool {
	annotations := obj.GetAnnotations()
	for _, key := range [...]string{portMap, portName, portValue} {
		if _, ok := annotations[key]; ok {
			return true
		}
	}
	return false
}
