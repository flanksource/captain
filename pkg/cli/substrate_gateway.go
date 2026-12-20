package cli

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
)

var substrateAPIFields = map[string]string{"ate-env-api": "env-api", "ate-api-server": "control"}

type substrateGateway struct {
	Spec struct {
		Listeners []struct {
			Protocol string `json:"protocol"`
			Hostname string `json:"hostname"`
			Port     int    `json:"port"`
		} `json:"listeners"`
	} `json:"spec"`
}

func substrateGateways(ctx context.Context, kube kubeClientOptions, issuer string) (substrateDiscovery, error) {
	result := substrateDiscovery{endpoints: map[string][]string{}}
	client, err := kubernetesDynamicClient(kube)
	if err != nil {
		return result, err
	}
	if issuer != "" {
		result.clientNamespace, err = substrateIssuerNamespace(ctx, client, issuer)
		if err != nil {
			return result, err
		}
	}
	gateways := schema.GroupVersionResource{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "gateways"}
	list, err := client.Resource(gateways).List(ctx, metav1.ListOptions{})
	if apierrors.IsNotFound(err) {
		return result, nil // Gateway API is optional on ingress-only clusters.
	}
	if err != nil {
		return result, fmt.Errorf("list Kubernetes gateways (disable discovery for manual entry): %w", err)
	}
	for _, gateway := range list.Items {
		key := substrateAPIFields[gateway.GetName()]
		if key == "" {
			continue
		}
		var record substrateGateway
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(gateway.Object, &record); err != nil {
			return result, fmt.Errorf("read gateway %s/%s: %w", gateway.GetNamespace(), gateway.GetName(), err)
		}
		for _, listener := range record.Spec.Listeners {
			if listener.Protocol != "HTTPS" || listener.Hostname == "" || strings.Contains(listener.Hostname, "*") {
				continue
			}
			result.endpoints[key] = append(result.endpoints[key], net.JoinHostPort(listener.Hostname, strconv.Itoa(listener.Port)))
		}
	}
	return result, nil
}

func substrateIssuerNamespace(ctx context.Context, client dynamic.Interface, name string) (string, error) {
	issuers := schema.GroupVersionResource{Group: "cert-manager.io", Version: "v1", Resource: "issuers"}
	list, err := client.Resource(issuers).List(ctx, metav1.ListOptions{FieldSelector: fields.OneTermEqualSelector("metadata.name", name).String()})
	if apierrors.IsNotFound(err) {
		return "", nil // Clusters without cert-manager have no Issuer resource.
	}
	if err != nil {
		return "", fmt.Errorf("find cert-manager issuer %q (set --namespace to skip lookup): %w", name, err)
	}
	var namespace string
	for _, issuer := range list.Items {
		if issuer.GetName() != name {
			continue
		}
		if namespace != "" {
			return "", fmt.Errorf("issuer %q exists in multiple namespaces, specify --namespace", name)
		}
		namespace = issuer.GetNamespace()
	}
	return namespace, nil
}
