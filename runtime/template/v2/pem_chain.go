/*
MIT License

Copyright (c) Microsoft Corporation.

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE

Original Author: Anish Ramasekar https://github.com/aramase
In: https://github.com/Azure/secrets-store-csi-driver-provider-azure/pull/332

This file is a local fork/adaptation of the original implementation.
It does not need to be kept up to date with Azure upstream due to divergences.
*/

package template

import (
	"bytes"
	"crypto/x509"
	"encoding/pem"
	"errors"
)

const (
	errNilCert           = "certificate is nil"
	errFoundDisjunctCert = "found multiple leaf or disjunct certificates"
	errNoLeafFound       = "no leaf certificate found"
	errChainCycle        = "constructing chain resulted in cycle"
)

type node struct {
	cert     *x509.Certificate
	parent   *node
	isParent bool
}

func isSelfIssuedRoot(cert *x509.Certificate) bool {
	return isRootCertificate(cert) && bytes.Equal(cert.RawSubject, cert.RawIssuer)
}

func isEquivalentCAVariant(a, b *x509.Certificate) bool {
	return a.IsCA && b.IsCA &&
		len(a.SubjectKeyId) > 0 &&
		bytes.Equal(a.SubjectKeyId, b.SubjectKeyId) &&
		bytes.Equal(a.RawSubject, b.RawSubject)
}

// fetchX509CertChains parses PEM-encoded certificates and returns them ordered
// as leaf -> intermediate(s) -> root when a single chain can be inferred from
// AuthorityKeyId/SubjectKeyId relationships.
//
// This is a formatting/templating helper only. It does not perform certificate
// trust validation: it does not verify signatures, expiry, hostnames, key usage,
// CA constraints, revocation, or trusted roots. Do not use a nil error from this
// function as proof that a certificate chain is valid or trusted; use
// crypto/x509.Certificate.Verify with explicit VerifyOptions for that purpose.
func fetchX509CertChains(data []byte) ([]*x509.Certificate, error) {
	var newCertChain []*x509.Certificate
	nodes, err := pemToNodes(data)
	if err != nil {
		return nil, err
	}

	// at the end of this computation, the output will be a single linked list
	// the tail of the list will be the root node (which has no parents)
	// the head of the list will be the leaf node (whose parent will be intermediate certs)
	// (head) leaf -> intermediates -> root (tail)
	for i := range nodes {
		// self-signed roots terminate a chain and must not link to another node
		// (for example, a cross-signed variant sharing the same SubjectKeyId)
		if isSelfIssuedRoot(nodes[i].cert) {
			continue
		}
		for j := range nodes {
			// ignore same node to prevent generating a cycle
			if i == j {
				continue
			}
			// if ith node AuthorityKeyId is same as jth node SubjectKeyId, jth node was used
			// to sign the ith certificate
			if len(nodes[j].cert.SubjectKeyId) > 0 && bytes.Equal(nodes[i].cert.AuthorityKeyId, nodes[j].cert.SubjectKeyId) {
				// Prefer a CA certificate over an end-entity certificate that happens
				// to reuse its issuer's key, and when both a self-signed root and a
				// cross-signed intermediate share the same SubjectKeyId, deterministically
				// prefer the non-root (cross-signed) CA variant regardless of input order.
				if nodes[i].parent == nil ||
					(!nodes[i].parent.cert.IsCA && nodes[j].cert.IsCA) ||
					(isEquivalentCAVariant(nodes[i].parent.cert, nodes[j].cert) && isSelfIssuedRoot(nodes[i].parent.cert) && !isSelfIssuedRoot(nodes[j].cert)) {
					nodes[i].parent = nodes[j]
				}
			}
		}
		if nodes[i].parent != nil {
			nodes[i].parent.isParent = true
			// Mark equivalent CA variants (such as a self-signed root alongside its
			// cross-signed intermediate) as referenced issuers without suppressing
			// unrelated certificates (for example, an extra leaf reusing the issuer key).
			for j := range nodes {
				if j != i && isEquivalentCAVariant(nodes[i].parent.cert, nodes[j].cert) {
					nodes[j].isParent = true
				}
			}
		}
	}

	var foundLeaf bool
	var leaf *node
	for i := range nodes {
		if !nodes[i].isParent {
			if foundLeaf {
				return nil, errors.New(errFoundDisjunctCert)
			}
			// this is the leaf node as it's not a parent for any other node
			leaf = nodes[i]
			foundLeaf = true
		}
	}

	if leaf == nil {
		return nil, errors.New(errNoLeafFound)
	}

	processedNodes := 0
	// iterate through the directed list and append the nodes to new cert chain
	for leaf != nil {
		processedNodes++
		// ensure we aren't stuck in a cyclic loop
		if processedNodes > len(nodes) {
			return nil, errors.New(errChainCycle)
		}
		newCertChain = append(newCertChain, leaf.cert)
		leaf = leaf.parent
	}
	return newCertChain, nil
}

// fetchCertChains returns PEM-encoded certificates ordered by
// fetchX509CertChains. It preserves the same non-validation semantics: the
// returned order is not proof of trust or cryptographic validity.
func fetchCertChains(data []byte) ([]byte, error) {
	var pemData []byte
	newCertChain, err := fetchX509CertChains(data)
	if err != nil {
		return nil, err
	}
	for _, cert := range newCertChain {
		b := &pem.Block{
			Type:  pemTypeCertificate,
			Bytes: cert.Raw,
		}
		pemData = append(pemData, pem.EncodeToMemory(b)...)
	}
	return pemData, nil
}

// pemToNodes decodes all PEM blocks in data as X.509 certificates and wraps
// them as chain-construction nodes.
//
// Like fetchX509CertChains, this only parses certificate syntax. A successfully
// parsed certificate is not necessarily trusted, currently valid, usable for a
// given purpose, or correctly signed by another certificate in the input.
func pemToNodes(data []byte) ([]*node, error) {
	nodes := make([]*node, 0)
	for {
		// decode pem to der first
		block, rest := pem.Decode(data)
		data = rest

		if block == nil {
			break
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, err
		}
		// this should not be the case because ParseCertificate should return a non nil
		// certificate when there is no error.
		if cert == nil {
			return nil, errors.New(errNilCert)
		}
		nodes = append(nodes, &node{
			cert:     cert,
			parent:   nil,
			isParent: false,
		})
	}
	return nodes, nil
}
