// Package cc2 is the driver of the Elegoo Centauri Carbon 2 for programs that
// bridge a printer on the user's own network to Replicator
// (workfort.replicator.v1, bridge.proto). It stores nothing and knows nothing of
// Replicator's server, database or configuration.
//
// Discover and ProbeHost find printers without any credential. A Driver holds
// the connection to one printer that the user has paired, known by its serial
// number:
//
//	d, err := cc2.New(cc2.Config{Host: ip, PinnedSerial: serial, AccessCode: code, AllowControl: allowed})
//	go d.Run(ctx, cc2.Handler{OnLink: link, OnTelemetry: telemetry})
//	p, err := d.Pause(gen)
//	if err == nil {
//		err = p.Wait(ctx)
//	}
//	reply := cc2.Reply(commandID, err)
//
// # Credentials
//
// The access code only goes to an address that has just said, in answer to a
// probe without any credential, that it is the paired printer. That is checked
// before each connection, for MQTT and for an upload. An address that answers with
// another serial number (ErrSerialMismatch), or not at all
// (ErrEndpointUnverified), gets nothing: the link goes down with a new
// generation, and the next attempt looks for the serial number on the network. No
// request uses a proxy or follows a redirect. The printer's protocol has no
// encryption and discovery is not authenticated, so this protects from an address
// that now belongs to another device, not from one that poses as the printer.
//
// # Control
//
// A Driver is read-only unless Config.AllowControl says otherwise. The seven
// verbs are all it can do to a printer. Each is for one connection, by its
// local_link_gen, runs once, and is never repeated.
//
// # Files
//
// Fetch downloads the file of an upload command from the storage, and gives it out
// only once its size and SHA-256 are those of the command. It connects to public
// addresses only. A storage on a private network needs the user's own word, in
// FetchOptions.TrustedStorage.
//
// # Outcomes
//
// A verb ends with nil (the printer accepted it), ErrRefused (it answered that it
// did not), ErrNotSent (no write to the printer ever began) or ErrUnknown (one
// began, and how it ended is not certain). Reply says so in the bridge's terms.
// Nothing here ever says that the bed is clear.
package cc2
