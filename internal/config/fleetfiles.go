package config

import (
	"encoding/json"
	"maps"
	"strings"
)

// WHERE THE COMPANY'S FILES ARE IS ONE THING, SAID IN SEVERAL SETTINGS of [StoreObjects]: which backend, and of a bucket its
// name, how it is reached and what its credentials are kept under. So they count all together or not at all, since a part of
// them would be another store. How large the bucket on the broker may get isn't one of them: it can be said beforehand.

// filesBlock is the block they are in.
const filesBlock = "store.objects"

// OfFiles reports whether the setting at path is one of those that say where the company's files are.
func OfFiles(path string) bool {
	under, is := strings.CutPrefix(path, filesBlock+".")
	return is && under != "nats_max_bytes"
}

// namesKey reports whether the one at path names what a credential is kept under ([StoreObjects.KeyNames]).
func namesKey(path string) bool {
	return path == filesBlock+".s3.access_key_id" || path == filesBlock+".s3.secret_access_key"
}

// Files is the store that the whole fleet is told to keep the company's files in, false where nobody says: they stay in the
// one that new files go into. An error is a store that this build can't read, as one is that a later build's setting says
// more of: that may be what tells which one it is.
func (f FleetSettings) Files() (_ StoreObjects, told bool, _ error) {
	said := maps.Clone(filesGiven(f.given))
	delete(said, "nats_max_bytes")
	if len(said) == 0 {
		return StoreObjects{}, false, nil
	}
	text, err := json.Marshal(said)
	if err != nil {
		return StoreObjects{}, false, err
	}
	o, err := storeObjectsAt(field(filesBlock), text)
	if err == nil {
		_, err = o.Told()
	}
	return o, true, err
}

// filesGiven is what given has in their block, nil for nothing.
func filesGiven(given map[string]any) map[string]any {
	store, _ := given["store"].(map[string]any)
	objects, _ := store["objects"].(map[string]any)
	return objects
}

// dropsBucket takes a bucket's settings out of is where asked changes the backend to one without a bucket, or has nobody say
// it any more. Where asked gives some of them itself they stay, for [FleetSettings.Files] to refuse.
func dropsBucket(is, asked map[string]any) {
	backend, moves := filesGiven(asked)["backend"]
	bucket, _ := filesGiven(asked)["s3"].(map[string]any)
	for _, value := range bucket {
		moves = moves && value == nil
	}
	if moves && backend != string(ObjectBackendS3) {
		delete(filesGiven(is), "s3")
	}
}
