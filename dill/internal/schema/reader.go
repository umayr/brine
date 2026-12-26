package schema

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
)

// scheme is that of the short names, such as dill:schema@0.43.0.
const scheme = "dill"

// readerCommand is the argument that makes a program Pkl's reader of the short
// names. It is not for people.
const readerCommand = "read-dill-names"

// modules are what the short names stand for.
var modules = map[string]string{"schema": "dill.pkl", "restic": "restic.pkl", "rclone": "rclone.pkl"}

var shortName = regexp.MustCompile(`^` + scheme + `:([a-z]+)(?:@([0-9]{1,9}\.[0-9]{1,9}\.[0-9]{1,9}))?$`)

// Pkl runs the program that evaluates again, as the reader. It is answered here
// and not in main, so that every program with Dill in it is one: another would
// begin its own work anew, and a test binary all of its tests.
func init() {
	if len(os.Args) != 3 || os.Args[1] != readerCommand {
		return
	}
	name, version, _ := strings.Cut(os.Args[2], "@")
	UseRelease(name, "v"+version)
	if err := Serve(os.Stdin, os.Stdout, scheme, module); err != nil {
		fmt.Fprintln(os.Stderr, "reading a dill: name:", err)
		os.Exit(1)
	}
	os.Exit(0)
}

// readerOption is the option that has Pkl ask this program for the short names.
// Pkl starts it only for a recipe that uses one.
func readerOption() (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("this program's own path: %w", err)
	}
	quoted := "'" + strings.ReplaceAll(self, "'", `'\''`) + "'"
	return fmt.Sprintf("--external-module-reader=%s=%s %s %s@%s", scheme, quoted, readerCommand, program, release), nil
}

// module is the text of the module that a short name stands for. Without a
// version that is the schema of whichever program reads it.
func module(uri string) (string, error) {
	m := shortName.FindStringSubmatch(uri)
	if m == nil || modules[m[1]] == "" {
		return "", fmt.Errorf("Dill has only %s:schema, %[1]s:restic and %[1]s:rclone, each as it is or with a full version, as in %s.", scheme, URI())
	}
	if m[2] != "" {
		if why := whyUnreadable(m[2]); why != "" {
			return "", errors.New(why)
		}
	}
	return standIn(modules[m[1]]), nil
}

// The messages of Pkl's external readers: each is an array of its code and a map.
// https://pkl-lang.org/main/current/bindings-specification/message-passing-api.html
const (
	readModuleRequest       = 0x28
	readModuleResponse      = 0x29
	initializeModuleRequest = 0x2e
	initializeModuleAnswer  = 0x2f
	closeReader             = 0x32
)

// Serve answers Pkl, as the reader of the modules of a scheme, until it closes
// the reader.
func Serve(in io.Reader, out io.Writer, scheme string, module func(uri string) (string, error)) error {
	r := bufio.NewReader(in)
	for {
		code, fields, err := readMessage(r)
		if err != nil {
			return err
		}
		reply := []byte{0x92}
		switch code {
		case closeReader:
			return nil
		case initializeModuleRequest:
			reply = append(reply, initializeModuleAnswer, 0x82)
			reply = append(appendText(reply, "requestId"), fields["requestId"].raw...)
			reply = append(appendText(reply, "spec"), 0x84)
			reply = appendText(appendText(reply, "scheme"), scheme)
			for _, no := range []string{"hasHierarchicalUris", "isLocal", "isGlobbable"} {
				reply = append(appendText(reply, no), 0xc2)
			}
		case readModuleRequest:
			reply = append(reply, readModuleResponse, 0x83)
			reply = append(appendText(reply, "requestId"), fields["requestId"].raw...)
			reply = append(appendText(reply, "evaluatorId"), fields["evaluatorId"].raw...)
			if text, err := module(fields["uri"].text); err != nil {
				reply = appendText(appendText(reply, "error"), err.Error())
			} else {
				reply = appendText(appendText(reply, "contents"), text)
			}
		default:
			return fmt.Errorf("Pkl sent message %#x, which is not known", code)
		}
		if _, err := out.Write(reply); err != nil {
			return err
		}
	}
}

// value is a value in MessagePack: as it was sent, and what it holds if it is
// text. Numbers are only sent back.
type value struct {
	raw  []byte
	text string
}

// readMessage reads a message whose map holds numbers and texts.
func readMessage(r *bufio.Reader) (code byte, fields map[string]value, err error) {
	head := make([]byte, 3)
	if _, err := io.ReadFull(r, head); err != nil {
		return 0, nil, err
	}
	if head[0] != 0x92 || head[1] > 0x7f || head[2]&0xf0 != 0x80 {
		return 0, nil, fmt.Errorf("Pkl sent %x, which is not a message", head)
	}
	fields = map[string]value{}
	for range head[2] & 0x0f {
		name, err := readValue(r)
		if err != nil {
			return 0, nil, err
		}
		if fields[name.text], err = readValue(r); err != nil {
			return 0, nil, err
		}
	}
	return head[1], fields, nil
}

func readValue(r *bufio.Reader) (value, error) {
	kind, err := r.ReadByte()
	if err != nil {
		return value{}, err
	}
	size, isText := 0, true
	switch {
	case kind <= 0x7f, kind >= 0xe0: // a small number
		return value{raw: []byte{kind}}, nil
	case kind >= 0xa0 && kind <= 0xbf:
		size = int(kind & 0x1f)
	case kind == 0xd9, kind == 0xda:
		length := make([]byte, 2)
		if _, err := io.ReadFull(r, length[0xda-kind:]); err != nil {
			return value{}, err
		}
		size = int(binary.BigEndian.Uint16(length))
	case kind >= 0xcc && kind <= 0xd3:
		size, isText = 1<<(kind&3), false
	default:
		return value{}, fmt.Errorf("Pkl sent a value of kind %#x, which is not known", kind)
	}
	data := make([]byte, size)
	if _, err := io.ReadFull(r, data); err != nil {
		return value{}, err
	}
	if !isText {
		return value{raw: append([]byte{kind}, data...)}, nil
	}
	return value{text: string(data)}, nil
}

func appendText(b []byte, text string) []byte {
	return append(binary.BigEndian.AppendUint16(append(b, 0xda), uint16(len(text))), text...)
}
