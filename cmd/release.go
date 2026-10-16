package cmd

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/kubeorch/cli/internal/release"
	"github.com/spf13/cobra"
)

func newReleaseCommand() *cobra.Command {
	command := &cobra.Command{Use: "release", Short: "Sign or verify explicitly supplied local release manifests", Args: cobra.NoArgs}
	command.AddCommand(newReleaseVerifyCommand(), newReleaseSignCommand())
	return command
}

func newReleaseVerifyCommand() *cobra.Command {
	var options release.VerifyOptions
	var mappings []string
	command := &cobra.Command{
		Use: "verify", Short: "Verify a local compatibility manifest and its declared local binary files",
		Long: "Authenticate a local manifest with an explicitly trusted Ed25519 public key, then verify every declared local binary. " +
			"Image digest references are authenticated metadata only. No files are downloaded, installed or executed. " +
			"A declared artifact subset does not establish publication or support for omitted platforms.",
		Args: cobra.NoArgs, SilenceUsage: true,
		RunE: func(command *cobra.Command, _ []string) error {
			options.Artifacts = make(map[string]string, len(mappings))
			for _, mapping := range mappings {
				id, path, ok := strings.Cut(mapping, "=")
				if !ok || id == "" || path == "" {
					return errors.New("artifact must be ID=LOCAL_PATH")
				}
				if _, found := options.Artifacts[id]; found {
					return errors.New("duplicate artifact mapping")
				}
				options.Artifacts[id] = path
			}
			result, err := release.Verify(command.Context(), options)
			if err != nil {
				return err
			}
			return json.NewEncoder(command.OutOrStdout()).Encode(result)
		},
	}
	command.Flags().StringVar(&options.ManifestPath, "manifest", "", "Local schema-v1 manifest JSON file (required)")
	command.Flags().StringVar(&options.SignaturePath, "signature", "", "Local detached base64 Ed25519 signature file (required)")
	command.Flags().StringVar(&options.PublicKeyPath, "public-key", "", "Externally trusted Ed25519 SPKI PEM public-key file (required)")
	command.Flags().StringVar(&options.ExpectedRelease, "expect-release", "", "Require this exact release-set version, for example v0.0.5")
	command.Flags().StringArrayVar(&mappings, "artifact", nil, "Declared file artifact ID=LOCAL_PATH; repeat for every file")
	for _, flag := range []string{"manifest", "signature", "public-key"} {
		_ = command.MarkFlagRequired(flag)
	}
	return command
}

func newReleaseSignCommand() *cobra.Command {
	var manifest, privateKey string
	command := &cobra.Command{
		Use: "sign", Short: "Emit a detached signature using an explicitly supplied existing local key",
		Long: "Sign the canonical local manifest with a supplied unencrypted Ed25519 PKCS8 private-key PEM file. " +
			"Writes only the base64 signature to stdout; redirect it to a signature file. Does not generate keys or verify artifact files.",
		Args: cobra.NoArgs, SilenceUsage: true,
		RunE: func(command *cobra.Command, _ []string) error {
			signature, err := release.Sign(manifest, privateKey)
			if err != nil {
				return err
			}
			_, err = command.OutOrStdout().Write(signature)
			return err
		},
	}
	command.Flags().StringVar(&manifest, "manifest", "", "Local schema-v1 manifest JSON file (required)")
	command.Flags().StringVar(&privateKey, "private-key", "", "Existing Ed25519 PKCS8 PEM private-key file (required)")
	_ = command.MarkFlagRequired("manifest")
	_ = command.MarkFlagRequired("private-key")
	return command
}

func init() { rootCmd.AddCommand(newReleaseCommand()) }
