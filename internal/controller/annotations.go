// Package controller collects named port declarations from Services across a cluster.
package controller

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/json"
)

const (
	portMap   = "kube-named-ports.io/port-map"
	portName  = "kube-named-ports.io/port-name"
	portValue = "kube-named-ports.io/port-value"
)

func declaredPorts(svc *corev1.Service) (map[string]int64, error) {
	annotations := svc.Annotations
	declarations := make(map[string]intstr.IntOrString)
	if raw, ok := annotations[portMap]; ok {
		duplicates, err := json.UnmarshalStrict([]byte(raw), &declarations, json.DisallowDuplicateFields)
		if err == nil {
			err = errors.Join(duplicates...)
		}
		if err != nil {
			return nil, fmt.Errorf("invalid port-map: %w", err)
		}
		if declarations == nil {
			return nil, errors.New("port-map must be a JSON object")
		}
	}
	name, hasName := annotations[portName]
	value, hasValue := annotations[portValue]
	if hasName != hasValue {
		return nil, errors.New("set both port-name and port-value")
	}
	if hasName {
		n, err := strconv.ParseInt(value, 10, 32)
		if err != nil {
			return nil, fmt.Errorf("invalid port-value: %w", err)
		}
		declarations[name] = intstr.FromInt32(int32(n))
	}
	ports := make(map[string]int64, len(declarations))
	for name, decl := range declarations {
		if errs := validation.IsDNS1035Label(name); len(errs) > 0 {
			return nil, fmt.Errorf("invalid port name %q: %s", name, strings.Join(errs, ", "))
		}
		n := decl.IntVal
		if decl.Type == intstr.String {
			var err error
			n, err = namedNodePort(svc, decl.StrVal)
			if err != nil {
				return nil, fmt.Errorf("resolve port %q: %w", name, err)
			}
		}
		if n < 1 || n > 65535 {
			return nil, fmt.Errorf("port %q is %d, outside the range 1 to 65535", name, n)
		}
		ports[name] = int64(n)
	}
	return ports, nil
}

func namedNodePort(svc *corev1.Service, name string) (int32, error) {
	if name == "" {
		return 0, errors.New("empty Service port name")
	}
	for _, p := range svc.Spec.Ports {
		if p.Name == name {
			if p.NodePort == 0 {
				return 0, fmt.Errorf("no nodePort allocated for Service port %q", name)
			}
			return p.NodePort, nil
		}
	}
	return 0, fmt.Errorf("no Service port named %q", name)
}

func desiredPorts(services []corev1.Service, log logr.Logger) map[string]int64 {
	ports := make(map[string]int64)
	owners := make(map[string]string)
	conflicts := make(map[string]bool)
	for i := range services {
		svc := &services[i]
		if !svc.DeletionTimestamp.IsZero() {
			continue
		}
		declared, err := declaredPorts(svc)
		if err != nil {
			log.Error(err, "Skipping Service with invalid port annotations", "service", client.ObjectKeyFromObject(svc))
			continue
		}
		owner := client.ObjectKeyFromObject(svc).String()
		for name, port := range declared {
			prev, exists := ports[name]
			switch {
			case !exists:
				owners[name], ports[name] = owner, port
			case prev != port && !conflicts[name]:
				log.Info("Services declare different numbers for the same port name",
					"name", name, "service", owners[name], "port", prev, "otherService", owner, "otherPort", port)
				conflicts[name] = true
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
