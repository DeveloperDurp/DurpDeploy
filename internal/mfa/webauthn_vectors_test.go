package mfa

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"testing"

	"github.com/go-webauthn/webauthn/protocol"
)

type webauthnRegistrationVector struct {
	body         []byte
	challenge    string
	credentialID []byte
}

type webauthnAssertionVector struct {
	body         []byte
	parsed       *protocol.ParsedCredentialAssertionData
	challenge    string
	credentialID []byte
	publicKey    []byte
}

func webauthnRegistrationPackedSelfES256(
	t *testing.T,
) webauthnRegistrationVector {
	t.Helper()

	const (
		attestationObjectHex = "a363666d74667061636b65646761747453746d74a263616c672663736967584630440220067a20754ab925005dbf378097c92120031581c73228d1fb4f5b881bcd7da98302207fc7b147558c7c0eba3af18bd9d121fa3d3a26d17fe3f220272178f473b6006d68617574684461746158a4bfabc37432958b063360d3ad6461c9c4735ae7f8edd46592a5e0f01452b2e4b55d00000000df850e09db6afbdfab51697791506cfc0020455ef34e2043a87db3d4afeb39bbcb6cc32df9347c789a865ecdca129cbef58ca5010203262001215820eb151c8176b225cc651559fecf07af450fd85802046656b34c18f6cf193843c5225820927b8aa427a2be1b8834d233a2d34f61f13bfd44119c325d5896e183fee484f2"
		clientDataJSONHex    = "7b2274797065223a22776562617574686e2e637265617465222c226368616c6c656e6765223a2265476e4374334c55745936366b336a506a796e6962506b31716e666644616966715a774c33417032392d55222c226f726967696e223a2268747470733a2f2f6578616d706c652e6f7267222c2263726f73734f726967696e223a66616c73652c22657874726144617461223a22636c69656e74446174614a534f4e206d617920626520657874656e6465642077697468206164646974696f6e616c206669656c647320696e20746865206675747572652c207375636820617320746869733a205539685458764b453255526b4d6e625f307859485667227d"
		credentialIDHex      = "455ef34e2043a87db3d4afeb39bbcb6cc32df9347c789a865ecdca129cbef58c"
		challengeHex         = "7869c2b772d4b58eba9378cf8f29e26cf935aa77df0da89fa99c0bdc0a76f7e5"
	)

	credentialID := webauthnDecodeHex(t, credentialIDHex)
	body := webauthnCredentialBody(t, credentialID, map[string]string{
		"attestationObject": base64.RawURLEncoding.EncodeToString(
			webauthnDecodeHex(t, attestationObjectHex),
		),
		"clientDataJSON": base64.RawURLEncoding.EncodeToString(
			webauthnDecodeHex(t, clientDataJSONHex),
		),
	})

	return webauthnRegistrationVector{
		body: body,
		challenge: base64.RawURLEncoding.EncodeToString(
			webauthnDecodeHex(t, challengeHex),
		),
		credentialID: credentialID,
	}
}

func webauthnAssertionNoneES256(t *testing.T) webauthnAssertionVector {
	t.Helper()

	const (
		authenticatorDataHex = "bfabc37432958b063360d3ad6461c9c4735ae7f8edd46592a5e0f01452b2e4b51900000000"
		clientDataJSONHex    = "7b2274797065223a22776562617574686e2e676574222c226368616c6c656e6765223a224f63446e55685158756c5455506f334a5558543049393770767a7a59425039745a63685879617630314167222c226f726967696e223a2268747470733a2f2f6578616d706c652e6f7267222c2263726f73734f726967696e223a66616c73657d"
		signatureHex         = "3046022100f50a4e2e4409249c4a853ba361282f09841df4dd4547a13a87780218deffcd380221008480ac0f0b93538174f575bf11a1dd5d78c6e486013f937295ea13653e331e87"
		credentialIDHex      = "f91f391db4c9b2fde0ea70189cba3fb63f579ba6122b33ad94ff3ec330084be4"
		challengeHex         = "39c0e7521417ba54d43e8dc95174f423dee9bf3cd804ff6d65c857c9abf4d408"
		credentialPubKeyHex  = "a5010203262001215820afefa16f97ca9b2d23eb86ccb64098d20db90856062eb249c33a9b672f26df61225820930a56b87a2fca66334b03458abf879717c12cc68ed73290af2e2664796b9220"
	)

	credentialID := webauthnDecodeHex(t, credentialIDHex)
	body := webauthnCredentialBody(t, credentialID, map[string]string{
		"authenticatorData": base64.RawURLEncoding.EncodeToString(
			webauthnDecodeHex(t, authenticatorDataHex),
		),
		"clientDataJSON": base64.RawURLEncoding.EncodeToString(
			webauthnDecodeHex(t, clientDataJSONHex),
		),
		"signature": base64.RawURLEncoding.EncodeToString(
			webauthnDecodeHex(t, signatureHex),
		),
	})
	parsed, err := protocol.ParseCredentialRequestResponseBytes(body)
	if err != nil {
		t.Fatalf("parse upstream assertion vector: %v", err)
	}

	return webauthnAssertionVector{
		body:   body,
		parsed: parsed,
		challenge: base64.RawURLEncoding.EncodeToString(
			webauthnDecodeHex(t, challengeHex),
		),
		credentialID: credentialID,
		publicKey:    webauthnDecodeHex(t, credentialPubKeyHex),
	}
}

func webauthnAssertionNoneES256LongCredentialID(
	t *testing.T,
) webauthnAssertionVector {
	t.Helper()

	const (
		authenticatorDataHex = "bfabc37432958b063360d3ad6461c9c4735ae7f8edd46592a5e0f01452b2e4b50d00000000"
		clientDataJSONHex    = "7b2274797065223a22776562617574686e2e676574222c226368616c6c656e6765223a22377833727057334f53505a307045664d396a75566d53574d36485a4935634f573875384d6f647047446a73222c226f726967696e223a2268747470733a2f2f6578616d706c652e6f7267222c2263726f73734f726967696e223a66616c73657d"
		signatureHex         = "304502203ecef83fb12a0cae7841055f9f87103a99fd14b424194bbf06c4623d3ee6e3fd022100d2ace346db262b1374a6b70faa51f518a42ddca13a4125ce6f5052a75bac9fb6"
		credentialIDHex      = "3a761a4e1674ad6c4305869435c0eee9c286172c229bb91b48b4ada140c0863417031305cce5b4a27a88d7fe728a5f5a627de771b4b40e77f187980c124f9fe832d7136010436a056cce716680587d23187cf1fc2c62ae86fc3e508ee9617ffc74fbc10488ec16ec5e9096328669a898709b655e549738c666c1ae6281dc3b5f733c251d3eefb76ee70a3805ca91bcc18e49c8dc7f63ebcb486ba8c3d6ab52b88ff72c6a5bb47c32f3ee8683a3ddc8abf60870448ec8a21b5bdcb183c7dead870255575a6df96eb1b6a2a1019780cba9e4887b17ff1164bbbcc10eb0d86ed75984cd3fa3419103024507dfd9ce8f92c56af7914cb0bb50b87ba82a312bb7dcd93028dbdcd6adb266979667158335171e3682d37755701edbf9d872846a291d49e57ef09da1ec637f5052ed2aa7407f7e61827468e94b461844f4c67be5fa9c6055a566f8fdfc29d4bf78a9ff275f552cc68ba543fa3962eea36fd1ea8453764577d021d0a181efc1f6100ab2e4110039e21ee16970bda7432b6134492155afc126295b3a2eccd12c66a68e340969e995e3e8c9c476e395cfc21203414110779474f1c9797406637dbe414f132519d3bf0ce4f01734ef0e1a12c3ad604ff15d766b1624db6a5a7ccbff7bc35c9908df94aba277e0af48f04ff3d16381c47e5a37ed3988a67a3b1ecaa926336b33391fff04128f869991c9fabd905b6fe3ceef5f8b630ec1c5d2636d5b1961ad5ca5004170f6f5e482792aad989b0287fe91e5c479403397152f1fa56aa79b156eb47e6c8ea3eb175c34cfb38ad8e772874639b1023d4d01395c94e55831671cc022aa6fa1e02a02c2e4abc776f6960e51f83b71a8c0f207b6a347573977812c9aa5480b0011aa739bd4b76c18c000cc4757cceccb920f007c40c00e37e5ab21476cd9f6054a8fffb55a108f5c706e2cea2049d81fd321ff47d2a5761b0800955ab1d4f4889f55a84e2601c684f17a4ade7453ea49591d0b59c8d9a765052f62219cf6ef4a5dd9539f0617d6ebbebce7c000455475d18449e25c49ef9a1e3efe18c09082ebe2058d7c347defaa92f0664553b805c7d76bbfce5f330aca220ac90a789380fc479ea0d8793205813cca590a912f699ad52f991a1bc0a503c3ec4b2a696719e3c26591a87127f7305cc7e72f4c8e39355ebb06a5b1042990f38710ee7aa612ee4374bb82e878585a70a96c2a6b47f101a4ff154be4fd76a3167577a5cc54d9167c154c69ac35485e44cc898b719e1be3cc9c0fb5624b8f8a0dae10947a41bf848b6c1bb33d1006ec077d7e286e3f2a7b4843716390119449fe2721e81a5ed2333d331c7120765da58fadae73c19d9a8c4509cf8ac1e9d98b799a5274509069739b5823f3fb496663820033426988eefca53e580e0f9e0dfe0992fc2e53a97e053639f98577058f995bdbd41cefdb"
		challengeHex         = "ef1deba56dce48f674a447ccf63b9599258ce87648e5c396f2ef0ca1da460e3b"
		credentialPubKeyHex  = "a50102032620012158203b8176b7504489cc593046d7988abb7905a742de6ac2cdc748a873c663e90cb12258201436d5edc9a75f23999eef9d5950a5c2455514ee1014084720f841a06b828a11"
	)

	credentialID := webauthnDecodeHex(t, credentialIDHex)
	body := webauthnCredentialBody(t, credentialID, map[string]string{
		"authenticatorData": base64.RawURLEncoding.EncodeToString(
			webauthnDecodeHex(t, authenticatorDataHex),
		),
		"clientDataJSON": base64.RawURLEncoding.EncodeToString(
			webauthnDecodeHex(t, clientDataJSONHex),
		),
		"signature": base64.RawURLEncoding.EncodeToString(
			webauthnDecodeHex(t, signatureHex),
		),
	})
	parsed, err := protocol.ParseCredentialRequestResponseBytes(body)
	if err != nil {
		t.Fatalf("parse upstream UV assertion vector: %v", err)
	}

	return webauthnAssertionVector{
		body:   body,
		parsed: parsed,
		challenge: base64.RawURLEncoding.EncodeToString(
			webauthnDecodeHex(t, challengeHex),
		),
		credentialID: credentialID,
		publicKey:    webauthnDecodeHex(t, credentialPubKeyHex),
	}
}

type webauthnAssertionResponseFields struct {
	credentialID      []byte
	userHandle        []byte
	authenticatorData []byte
}

func webauthnAssertionBody(
	t *testing.T,
	vector webauthnAssertionVector,
	fields webauthnAssertionResponseFields,
) []byte {
	t.Helper()

	authenticatorData := vector.parsed.Raw.AssertionResponse.AuthenticatorData
	if len(fields.authenticatorData) != 0 {
		authenticatorData = fields.authenticatorData
	}
	response := map[string]string{
		"authenticatorData": base64.RawURLEncoding.EncodeToString(
			authenticatorData,
		),
		"clientDataJSON": base64.RawURLEncoding.EncodeToString(
			vector.parsed.Raw.AssertionResponse.ClientDataJSON,
		),
		"signature": base64.RawURLEncoding.EncodeToString(
			vector.parsed.Raw.AssertionResponse.Signature,
		),
	}
	if len(fields.userHandle) != 0 {
		response["userHandle"] = base64.RawURLEncoding.EncodeToString(
			fields.userHandle,
		)
	}
	return webauthnCredentialBody(t, fields.credentialID, response)
}

func webauthnCredentialBody(
	t *testing.T,
	credentialID []byte,
	response map[string]string,
) []byte {
	t.Helper()

	encodedID := base64.RawURLEncoding.EncodeToString(credentialID)
	body, err := json.Marshal(map[string]any{
		"id":       encodedID,
		"rawId":    encodedID,
		"type":     "public-key",
		"response": response,
	})
	if err != nil {
		t.Fatalf("marshal upstream vector: %v", err)
	}
	return body
}

func webauthnDecodeHex(t *testing.T, value string) []byte {
	t.Helper()

	decoded, err := hex.DecodeString(value)
	if err != nil {
		t.Fatalf("decode upstream vector: %v", err)
	}
	return decoded
}
