package desktop

import (
	"context"
	"errors"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/keystore"
)

var errKeyLost = errors.New("the controller key is missing, but endpoint credentials, trusted runtimes or a " +
	"reservation authority made with it remain")

// endpointCredentialSigner opens the controller key for the endpoint handler, making it only as
// initializeEndpointKey allows.
func endpointCredentialSigner(reservationRoot func() (string, error)) func(context.Context, string) (control.LabSigner, error) {
	return func(ctx context.Context, dataDir string) (control.LabSigner, error) {
		keys, err := keystore.OpenContext(ctx, dataDir)
		if err != nil {
			return nil, err
		}

		_, err = keys.PublicKey()
		if errors.Is(err, keystore.ErrNoKey) {
			err = initializeEndpointKey(dataDir, reservationRoot, keys)
			if errors.Is(err, keystore.ErrKeyExists) {
				_, err = keys.PublicKey()
			}
		}

		if err != nil {
			return nil, err
		}

		return keys, nil
	}
}

// initializeEndpointKey makes the controller key only while nothing made with an earlier one remains: a
// new key would read stored credentials as damaged, and trusted runtimes and the reservation authority
// would refuse it. Replacing a lost key is init-key's, explicitly.
func initializeEndpointKey(dataDir string, reservationRoot func() (string, error), keys keystore.KeyStore) error {
	if reservationRoot == nil {
		return control.ErrReservationUnavailable
	}

	made, err := control.StoredEndpointCredentialsExist(dataDir)
	if err != nil {
		return err
	}

	state, err := control.LoadRuntimeState(dataDir)
	if err != nil {
		return err
	}

	root, err := reservationRoot()
	if err != nil {
		return err
	}

	absent, err := control.ReservationAuthorityAbsent(root)
	if err != nil {
		return err
	}

	if made || len(state.Runtimes) != 0 || !absent { // a binding always names a trusted runtime
		// A concurrent request may have made the key, and the state found, since this one saw none.
		if _, err := keys.PublicKey(); err == nil {
			return keystore.ErrKeyExists
		}

		return errKeyLost
	}

	return keys.Initialize()
}
