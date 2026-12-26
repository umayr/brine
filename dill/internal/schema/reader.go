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

var shortName = regexp.MustCompile(`^` + scheme + `:([a-z]+)@([0-9]{1,9}\.[0-9]{1,9}\.[0-9]{1,9})$`)

// Pkl runs the program that evaluates again, as the reader. It is answered here
// and not in main, so that every program with Dill in it is one: another would
// begin its own work anew, and a test binary all of its tests.
func init() {
	if len(os.Args) != 4 || os.Args[1] != readerCommand {
		return
	}
	name, version, _ := strings.Cut(os.Args[2], "@")
	UseRelease(name, "v"+version)
	if err := answer(os.Stdin, os.Stdout, os.Args[3] == "strict"); err != nil {
		fmt.Fprintln(os.Stderr, "reading a dill: name:", err)
		os.Exit(1)
	}
	os.Exit(0)
}

// readerOption is the option that has Pkl ask this program for the short names.
// Pkl starts it only for a recipe that uses one. strict is as for module.
func readerOption(strict bool) (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("this program's own path: %w", err)
	}
	quoted := "'" + strings.ReplaceAll(self, "'", `'\''`) + "'"
	mode := "types"
	if strict {
		mode = "strict"
	}
	return fmt.Sprintf("--external-module-reader=%s=%s %s %s@%s %s", scheme, quoted, readerCommand, program, release, mode), nil
}

// module is the text of the module that a short name stands for.
//
// dill:schema without a version is for files that take only types from it, and so
// belong to the recipe that imports them. What amends it fails when its output is
// made; strict refuses the name itself, which has Pkl name the file and the line.
func module(uri string, strict bool) (string, error) {
	m := shortName.FindStringSubmatch(uri)
	if m == nil {
		if uri == scheme+":schema" && !strict {
			return standIn(modules["schema"]) + fmt.Sprintf("output { text = throw(#\"%s\"#) }\n", needsVersion("schema")), nil
		}
		name, _, _ := strings.Cut(strings.TrimPrefix(uri, scheme+":"), "@")
		return "", errors.New(needsVersion(name))
	}
	file := modules[m[1]]
	if file == "" {
		return "", fmt.Errorf("Dill has no %s:%s, only %[1]s:schema, %[1]s:restic and %[1]s:rclone.", scheme, m[1])
	}
	if why := whyUnreadable(m[2]); why != "" {
		return "", errors.New(why)
	}
	return standIn(file), nil
}

// needsVersion says which line to write in place of a short name without a full
// version.
func needsVersion(name string) string {
	line := fmt.Sprintf("amends %q", URI())
	if name != "schema" && modules[name] != "" {
		line = fmt.Sprintf("import %q as %s", scheme+":"+name+"@"+Version(), name)
	}
	return "This needs the full version of Dill it is written for: " + line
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

// answer answers Pkl until it closes the reader.
func answer(in io.Reader, out io.Writer, strict bool) error {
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
			if text, err := module(fields["uri"].text, strict); err != nil {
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
