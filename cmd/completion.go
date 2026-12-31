package cmd

import (
	"strings"

	"github.com/spf13/cobra"
)

const (
	mongodbServiceName = "mongodb"
	uiServiceName      = "ui"
)

var serviceNames = []string{coreHealthServiceName, mongodbServiceName, uiServiceName}

func completeServiceNames(_ *cobra.Command, _ []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	matches := make([]string, 0, len(serviceNames))
	for _, name := range serviceNames {
		if strings.HasPrefix(name, toComplete) {
			matches = append(matches, name)
		}
	}
	return matches, cobra.ShellCompDirectiveNoFileComp
}

func completeFirstArgServiceName(_ *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	if len(args) > 0 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	return completeServiceNames(nil, args, toComplete)
}
