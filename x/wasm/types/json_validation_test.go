package types

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	gogoproto "github.com/cosmos/gogoproto/proto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	protov2 "google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/dynamicpb"

	// in-tree x/tx: the copy wasmd uses; the standalone module would double-register and panic
	"github.com/cosmos/cosmos-sdk/x/tx/signing/aminojson"
)

// shortEscapes are all JSON escapes other than \uXXXX
var shortEscapes = []string{`\"`, `\\`, `\/`, `\b`, `\f`, `\n`, `\r`, `\t`}

func TestRawContractMessageValidateBasic(t *testing.T) {
	specs := map[string]struct {
		src    string
		expErr bool
	}{
		"object":                             {src: `{"foo":"bar"}`},
		"top level scalar":                   {src: `"foo"`},
		"surrogate pair":                     {src: `{"a":"🚀"}`},
		"surrogate pair upper case hex":      {src: `{"a":"🚀"}`},
		"surrogate pair in key":              {src: `{"🚀":1}`},
		"raw non ascii":                      {src: `{"a":"🚀é"}`},
		"replacement char escaped":           {src: `{"burn":{"token_id":"gallery�\/�"}}`},
		"replacement char raw":               {src: `{"a":"�"}`},
		"non surrogate boundaries":           {src: `{"a":"퟿"}`},
		"short escapes":                      {src: `{"a":"\" \\ \/ \b \f \n \r \t"}`},
		"escaped backslash before u":         {src: `{"a":"\\ud800"}`},
		"escaped backslash before pair":      {src: `{"a":"\\🚀"}`},
		"same key in sibling objects":        {src: `{"a":{"a":1},"b":{"a":2}}`},
		"same key in array elements":         {src: `[{"a":1},{"a":2}]`},
		"same key in nested object":          {src: `{"a":{"a":{"a":1}}}`},
		"keys differing in case":             {src: `{"a":1,"A":2}`},
		"key after nested container":         {src: `{"a":[{"b":1}],"b":{"a":2},"c":3}`},
		"same string as key and values":      {src: "{ \"a\" : \"a\" , \"b\" :\t[ \"a\" , \"a\" ] }"},
		"duplicate key with whitespace":      {src: "{ \"a\" : 1 ,\n\"a\"\r\n:\t2 }", expErr: true},
		"duplicate escaped key with braces":  {src: `{"\u007b}":1,"{\u007d":2}`, expErr: true},
		"invalid json":                       {src: `{"a":`, expErr: true},
		"empty":                              {src: ``, expErr: true},
		"lone high surrogate":                {src: `{"a":"\ud83d"}`, expErr: true},
		"lone high surrogate before char":    {src: `{"a":"\ud83dx\ude80"}`, expErr: true},
		"lone low surrogate":                 {src: `{"a":"\ude80"}`, expErr: true},
		"reversed surrogate pair":            {src: `{"a":"\ude80\ud83d"}`, expErr: true},
		"high surrogate twice":               {src: `{"a":"\ud83d🚀"}`, expErr: true},
		"high surrogate before non low":      {src: `{"a":"\ud83dA"}`, expErr: true},
		"surrogate halves across strings":    {src: `["\ud83d","\ude80"]`, expErr: true},
		"lone surrogate in key":              {src: `{"\ud83d":1}`, expErr: true},
		"invalid utf8":                       {src: "{\"a\":\"x\xffy\"}", expErr: true},
		"utf8 encoded surrogate":             {src: "{\"a\":\"\xed\xa0\xbd\"}", expErr: true},
		"overlong utf8":                      {src: "{\"a\":\"\xc0\xaf\"}", expErr: true},
		"duplicate key":                      {src: `{"a":1,"a":2}`, expErr: true},
		"duplicate key nested":               {src: `{"x":{"a":1,"a":2}}`, expErr: true},
		"duplicate key in array element":     {src: `[{"a":1,"a":1}]`, expErr: true},
		"duplicate key after nested object":  {src: `{"a":{"b":1},"a":2}`, expErr: true},
		"duplicate key via escape":           {src: `{"a":1,"a":2}`, expErr: true},
		"duplicate key via surrogate escape": {src: `{"🚀":1,"🚀":2}`, expErr: true},
		"large integer":                      {src: `{"a":9007199254740993}`},
		"number with exponent":               {src: `{"a":1e2}`},
	}
	for _, esc := range shortEscapes {
		specs["high surrogate before "+esc] = struct {
			src    string
			expErr bool
		}{src: `{"a":"\ud83d` + esc + `\ude80"}`, expErr: true}
	}
	for name, spec := range specs {
		t.Run(name, func(t *testing.T) {
			msg := RawContractMessage(spec.src)
			gotErr := msg.ValidateBasic()
			if spec.expErr {
				assert.Error(t, gotErr)
				return
			}
			assert.NoError(t, gotErr)
		})
	}
}

// string collision: byte-distinct messages, equal sign bytes.
func TestLegacyAminoJSONCollisionRejected(t *testing.T) {
	for _, esc := range shortEscapes {
		t.Run(esc, func(t *testing.T) {
			signed := MsgExecuteContractFixture(func(m *MsgExecuteContract) {
				m.Msg = RawContractMessage(`{"burn":{"token_id":"gallery�` + esc + `�"}}`)
			})
			broadcast := MsgExecuteContractFixture(func(m *MsgExecuteContract) {
				m.Msg = RawContractMessage(`{"burn":{"token_id":"gallery\ud83d` + esc + `\ude80"}}`)
			})
			require.Equal(t, legacyAminoJSONSignBytes(t, signed), legacyAminoJSONSignBytes(t, broadcast)) // same sign bytes

			assert.NoError(t, signed.ValidateBasic())
			assert.ErrorIs(t, broadcast.ValidateBasic(), ErrInvalid)
		})
	}
}

// every signable type rejects a lossy message.
func TestLossyContractMsgRejectedOnAllEntryPoints(t *testing.T) {
	const (
		anyAddress   = "cosmos1qyqszqgpqyqszqgpqyqszqgpqyqszqgpqyqszqgpqyqszqgpqyqs2m6sx4"
		contractAddr = "cosmos14hj2tavq8fpesdwxxcu44rty3hh90vhujrvcmstl4zr3txmfvw9s4hmalr"
	)
	specs := map[string]func(msg RawContractMessage) error{
		"MsgInstantiateContract": func(msg RawContractMessage) error {
			return MsgInstantiateContractFixture(func(m *MsgInstantiateContract) { m.Msg = msg }).ValidateBasic()
		},
		"MsgInstantiateContract2": func(msg RawContractMessage) error {
			return MsgInstantiateContract2{Sender: anyAddress, CodeID: 1, Label: "testing", Msg: msg, Salt: []byte("salt")}.ValidateBasic()
		},
		"MsgExecuteContract": func(msg RawContractMessage) error {
			return MsgExecuteContractFixture(func(m *MsgExecuteContract) { m.Msg = msg }).ValidateBasic()
		},
		"MsgMigrateContract": func(msg RawContractMessage) error {
			return MsgMigrateContract{Sender: anyAddress, Contract: contractAddr, CodeID: 1, Msg: msg}.ValidateBasic()
		},
		"MsgSudoContract": func(msg RawContractMessage) error {
			return MsgSudoContract{Authority: anyAddress, Contract: contractAddr, Msg: msg}.ValidateBasic()
		},
		"MsgStoreAndInstantiateContract": func(msg RawContractMessage) error {
			return MsgStoreAndInstantiateContract{Authority: anyAddress, WASMByteCode: []byte("foo"), Label: "testing", Msg: msg}.ValidateBasic()
		},
		"MsgStoreAndMigrateContract": func(msg RawContractMessage) error {
			return MsgStoreAndMigrateContract{Authority: anyAddress, WASMByteCode: []byte("foo"), Contract: contractAddr, Msg: msg}.ValidateBasic()
		},
		"AcceptedMessagesFilter": func(msg RawContractMessage) error {
			return NewAcceptedMessagesFilter(msg).ValidateBasic()
		},
		"InstantiateContractProposal": func(msg RawContractMessage) error {
			return InstantiateContractProposalFixture(func(p *InstantiateContractProposal) { p.Msg = msg }).ValidateBasic()
		},
		"InstantiateContract2Proposal": func(msg RawContractMessage) error {
			return InstantiateContract2ProposalFixture(func(p *InstantiateContract2Proposal) { p.Msg = msg }).ValidateBasic()
		},
		"StoreAndInstantiateContractProposal": func(msg RawContractMessage) error {
			return StoreAndInstantiateContractProposalFixture(func(p *StoreAndInstantiateContractProposal) { p.Msg = msg }).ValidateBasic()
		},
		"MigrateContractProposal": func(msg RawContractMessage) error {
			return MigrateContractProposalFixture(func(p *MigrateContractProposal) { p.Msg = msg }).ValidateBasic()
		},
		"SudoContractProposal": func(msg RawContractMessage) error {
			return SudoContractProposalFixture(func(p *SudoContractProposal) { p.Msg = msg }).ValidateBasic()
		},
		"ExecuteContractProposal": func(msg RawContractMessage) error {
			return ExecuteContractProposalFixture(func(p *ExecuteContractProposal) { p.Msg = msg }).ValidateBasic()
		},
	}
	for name, validate := range specs {
		t.Run(name, func(t *testing.T) {
			require.NoError(t, validate(RawContractMessage(`{"burn":{"token_id":"gallery�\/�"}}`)))
			assert.Error(t, validate(RawContractMessage(`{"burn":{"token_id":"gallery\ud83d\/\ude80"}}`)))
			assert.Error(t, validate(RawContractMessage(`{"burn":{"token_id":"a","token_id":"b"}}`)))
		})
	}
}

// accepted messages are never altered by the lossy Amino decoding.
func FuzzRawContractMessageValidateBasic(f *testing.F) {
	for _, s := range []string{
		`{"foo":"bar"}`, `{"a":"🚀"}`, `{"a":"\ud83d\/\ude80"}`, `{"a":"\ude80"}`,
		`{"a":"\\ud800"}`, `{"a":1,"a":2}`, `[{"a":1},{"a":2}]`, "{\"a\":\"\xff\"}", `1e700`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, src []byte) {
		msg := RawContractMessage(src)
		if err := msg.ValidateBasic(); err != nil {
			return
		}
		require.True(t, json.Valid(src))

		var obj any
		if err := json.Unmarshal(src, &obj); err != nil {
			return // out of float64 range: no sign bytes exist
		}
		normalized, err := json.Marshal(obj)
		require.NoError(t, err)
		hasReplacementChar := func(bz []byte) bool {
			return bytes.Contains(bz, []byte("�")) || strings.Contains(strings.ToLower(string(bz)), "ufffd")
		}
		if !hasReplacementChar(src) {
			assert.False(t, hasReplacementChar(normalized), "lossy decoding of %q", src)
		}
	})
}

func legacyAminoJSONSignBytes(t *testing.T, msg gogoproto.Message) []byte {
	t.Helper()
	desc, err := gogoproto.HybridResolver.FindDescriptorByName(protoreflect.FullName(gogoproto.MessageName(msg)))
	require.NoError(t, err)
	dynMsg := dynamicpb.NewMessage(desc.(protoreflect.MessageDescriptor))
	bz, err := gogoproto.Marshal(msg)
	require.NoError(t, err)
	require.NoError(t, protov2.Unmarshal(bz, dynMsg))
	signBz, err := aminojson.NewEncoder(aminojson.EncoderOptions{}).Marshal(dynMsg)
	require.NoError(t, err)
	return signBz
}
