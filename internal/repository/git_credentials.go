package repository

import (
	"encoding/json"
	"errors"

	"durpdeploy/internal/gitsteps"
)

var errGitCredentialEncryption = errors.New(
	"secret encryption is required for Git credentials",
)

// StoredGitStepSource is the persisted source and its optional ciphertext.
type StoredGitStepSource struct {
	gitsteps.Source
	EncryptedCredential string `json:"encrypted_credential,omitempty"`
}

func (r *Repository) EncryptGitCredential(
	credential gitsteps.HTTPSCredential,
) (string, error) {
	if r.secrets == nil {
		return "", errGitCredentialEncryption
	}
	encoded, err := json.Marshal([2]string{
		credential.Username,
		credential.Password,
	})
	if err != nil {
		return "", err
	}
	return r.secrets.Encrypt(string(encoded))
}

func (r *Repository) DecryptGitCredential(
	encrypted string,
) (gitsteps.HTTPSCredential, error) {
	var credential gitsteps.HTTPSCredential
	if encrypted == "" {
		return credential, nil
	}
	if r.secrets == nil {
		return credential, errGitCredentialEncryption
	}
	plaintext, err := r.secrets.Decrypt(encrypted)
	var pair [2]string
	if err != nil || json.Unmarshal([]byte(plaintext), &pair) != nil {
		return gitsteps.HTTPSCredential{}, errors.New(
			"cannot decrypt Git credentials",
		)
	}
	credential = gitsteps.HTTPSCredential{
		Username: pair[0],
		Password: pair[1],
	}
	if credential == (gitsteps.HTTPSCredential{}) ||
		credential.Validate() != nil {
		return gitsteps.HTTPSCredential{}, errors.New(
			"cannot decrypt Git credentials",
		)
	}
	return credential, nil
}
