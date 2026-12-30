/*
Copyright © The ESO Authors

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

	https://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/yaml"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	"github.com/external-secrets/external-secrets/apis/externalsecrets/v1alpha1"
	"github.com/external-secrets/external-secrets/pkg/controllers/externalsecret/target"
	"github.com/external-secrets/external-secrets/pkg/controllers/templating"
	"github.com/external-secrets/external-secrets/runtime/template/v2/inline"
)

// version is filled during build time.
var version string

var (
	templateFile              string
	secretDataFile            string
	outputFile                string
	templateFromConfigMapFile string
	templateFromSecretFile    string
	showVersion               bool
)

func init() {
	rootCmd.AddCommand(templateCmd)
	templateCmd.Flags().StringVar(&templateFile, "source-templated-object", "", "Link to a file containing the object that contains the template")
	templateCmd.Flags().StringVar(&secretDataFile, "source-secret-data-file", "", "Link to a file containing secret data in form of map[string][]byte")
	templateCmd.Flags().StringVar(&templateFromConfigMapFile, "template-from-config-map", "", "Link to a file containing config map data for TemplateFrom.ConfigMap")
	templateCmd.Flags().StringVar(&templateFromSecretFile, "template-from-secret", "", "Link to a file containing config map data for TemplateFrom.Secret")
	templateCmd.Flags().StringVar(&outputFile, "output", "", "If set, the output will be written to this file")
	templateCmd.Flags().BoolVar(&showVersion, "version", false, "If set, only print the version and exit")
}

var templateCmd = &cobra.Command{
	Use:   "template",
	Short: "given an input and a template provides an output",
	Long:  `Given an input that mimics a secret's data section and a template it produces an output of the render template.`,
	RunE:  templateRun,
}

func templateRun(_ *cobra.Command, _ []string) error {
	if version == "" {
		version = "0.0.0-dev"
	}

	if showVersion {
		fmt.Printf("version: %s\n", version)

		os.Exit(0)
	}

	ctx := context.Background()
	obj := &unstructured.Unstructured{}
	content, err := os.ReadFile(filepath.Clean(templateFile))
	if err != nil {
		return fmt.Errorf("could not read template file: %w", err)
	}

	if err := yaml.Unmarshal(content, obj); err != nil {
		return fmt.Errorf("could not unmarshal template: %w", err)
	}

	es, path, err := externalSecretFromSourceObject(obj)
	if err != nil {
		return err
	}

	data := map[string][]byte{}
	sourceDataContent, err := os.ReadFile(filepath.Clean(secretDataFile))
	if err != nil {
		return fmt.Errorf("could not read source secret file: %w", err)
	}

	if err := yaml.Unmarshal(sourceDataContent, &data); err != nil {
		return fmt.Errorf("could not unmarshal secret: %w", err)
	}

	var reader fileReader
	if err := setupFromConfigAndFromSecret(&reader); err != nil {
		return fmt.Errorf("could not setup from secret: %w", err)
	}

	// The steps of the controller, with three replacements: the files as the source of the
	// templates, the inline renderer, and a writer that prints.
	loaded, err := templating.Load(ctx, reader, templating.Spec{Template: es.Spec.Target.Template, Namespace: es.Namespace, Path: path})
	if err != nil {
		return fmt.Errorf("could not load template: %w", err)
	}

	// No time limit: the user watches the run and can interrupt it.
	session := inline.New("", "", 0).Open(ctx)
	defer session.Close()
	templated, labels, annotations, err := session.RenderSecret(data, loaded.Templates())
	if err != nil {
		return fmt.Errorf("could not render template: %w", loaded.Explain(err))
	}

	// The scheme tells the owner reference of creationPolicy Owner what an ExternalSecret is.
	scheme := runtime.NewScheme()
	if err := esv1.AddToScheme(scheme); err != nil {
		return err
	}
	secret, err := target.BuildSecret(scheme, es, nil, data, templated, labels, annotations)
	if err != nil {
		return fmt.Errorf("could not build secret: %w", err)
	}

	out := os.Stdout
	if outputFile != "" {
		f, err := os.Create(filepath.Clean(outputFile))
		if err != nil {
			return fmt.Errorf("could not create output file: %w", err)
		}
		defer func() {
			_ = f.Close()
		}()

		out = f
	}

	return YAMLSecretWriter{Out: out}.Write(secret)
}

// YAMLSecretWriter prints a Secret as YAML. It holds no validating client and applies none of
// its rules: nothing reaches a cluster, and the user reads the output.
type YAMLSecretWriter struct{ Out io.Writer }

// Write prints the Secret.
func (w YAMLSecretWriter) Write(secret *corev1.Secret) error {
	content, err := yaml.Marshal(secret)
	if err != nil {
		return fmt.Errorf("could not marshal secret: %w", err)
	}

	_, err = fmt.Fprintln(w.Out, string(content))

	return err
}

// externalSecretFromSourceObject returns the ExternalSecret to build a Secret from, and where
// the source object holds its template.
// shortcut: a PushSecret is built as an ExternalSecret with the same template, so the output
// has the managed label and the data hash of an ExternalSecret target, and not the keys of
// the source Secret that the template leaves alone; upgrade when users debug PushSecret
// metadata with esoctl.
func externalSecretFromSourceObject(obj *unstructured.Unstructured) (*esv1.ExternalSecret, string, error) {
	es := &esv1.ExternalSecret{}
	switch obj.GetKind() {
	case "ExternalSecret":
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, es); err != nil {
			return nil, "", err
		}

		return es, "spec.target.template", nil
	case "PushSecret":
		ps := &v1alpha1.PushSecret{}
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, ps); err != nil {
			return nil, "", err
		}

		es.ObjectMeta = ps.ObjectMeta
		es.Spec.Target.Template = ps.Spec.Template
		return es, "spec.template", nil
	default:
		return nil, "", fmt.Errorf("unsupported template kind %s", obj.GetKind())
	}
}

// fileReader serves the template sources from the files that the flags name. One file answers
// every ConfigMap that the templates name, and one every Secret.
type fileReader struct {
	configMap *corev1.ConfigMap // nil without --template-from-config-map
	secret    *corev1.Secret    // nil without --template-from-secret
}

// ConfigMap returns the ConfigMap of --template-from-config-map.
func (r fileReader) ConfigMap(_ context.Context, _, name string) (*corev1.ConfigMap, error) {
	if r.configMap == nil {
		return nil, apierrors.NewNotFound(corev1.Resource("configmaps"), name)
	}
	return r.configMap, nil
}

// Secret returns the Secret of --template-from-secret.
func (r fileReader) Secret(_ context.Context, _, name string) (*corev1.Secret, error) {
	if r.secret == nil {
		return nil, apierrors.NewNotFound(corev1.Resource("secrets"), name)
	}
	return r.secret, nil
}

func setupFromConfigAndFromSecret(r *fileReader) error {
	if templateFromConfigMapFile != "" {
		var configMap corev1.ConfigMap
		configMapContent, err := os.ReadFile(filepath.Clean(templateFromConfigMapFile))
		if err != nil {
			return err
		}

		if err := yaml.Unmarshal(configMapContent, &configMap); err != nil {
			return fmt.Errorf("could not unmarshal configmap: %w", err)
		}

		r.configMap = &configMap
	}

	if templateFromSecretFile != "" {
		var secret corev1.Secret
		secretContent, err := os.ReadFile(filepath.Clean(templateFromSecretFile))
		if err != nil {
			return err
		}

		if err := yaml.Unmarshal(secretContent, &secret); err != nil {
			return fmt.Errorf("could not unmarshal secret: %w", err)
		}

		r.secret = &secret
	}
	return nil
}
