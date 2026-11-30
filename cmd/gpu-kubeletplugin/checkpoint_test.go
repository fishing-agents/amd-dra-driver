/*
Copyright (c) Advanced Micro Devices, Inc. All rights reserved.

Licensed under the Apache License, Version 2.0 (the \"License\");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

     http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an \"AS IS\" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	drapbv1 "k8s.io/kubelet/pkg/apis/dra/v1beta1"
	cdiapi "tags.cncf.io/container-device-interface/pkg/cdi"
	cdispec "tags.cncf.io/container-device-interface/specs-go"

	checkpointapi "github.com/ROCm/k8s-gpu-dra-driver/internal/api/checkpoint"
)

// fixtureCheckpointState is the content of testdata/legacy-checkpoint.json,
// which was written by the kubelet checkpointmanager-based code.
func fixtureCheckpointState() *CheckpointState {
	slot := 1
	return &CheckpointState{
		PreparedClaims: PreparedClaims{
			"claim-uid-1": PreparedDevices{
				{
					Device: drapbv1.Device{RequestNames: []string{"gpu"}, PoolName: "node-a", DeviceName: "gpu-0-129", CdiDeviceIds: []string{"amd.com/gpu=claim-uid-1-gpu-0-129"}},
					ContainerEdits: &cdiapi.ContainerEdits{ContainerEdits: &cdispec.ContainerEdits{
						Env:         []string{"AMD_VISIBLE_DEVICES=0"},
						DeviceNodes: []*cdispec.DeviceNode{{Path: "/dev/dri/renderD128"}},
						Mounts:      []*cdispec.Mount{{HostPath: "/opt/hook", ContainerPath: "/opt/hook", Options: []string{"ro", "bind"}}},
					}},
					ShareKey:     "claim-uid-1/gpu/gpu-0-129/",
					ComputeUnits: []int{0, 1, 2, 3},
				},
				{
					Device:        drapbv1.Device{RequestNames: []string{"part"}, PoolName: "node-a", DeviceName: "gpu-1-cpx-nps4-0", CdiDeviceIds: []string{"amd.com/gpu=claim-uid-1-gpu-1-cpx-nps4-0-1"}},
					PartitionSlot: &slot,
					ShareKey:      "claim-uid-1/part/gpu-1-cpx-nps4-0/",
				},
			},
		},
		ActiveMemoryMode: "nps4",
		GPUComputeModes:  map[int]string{0: "spx", 1: "cpx"},
		MemoryReload:     &MemoryReloadMarker{Mode: "nps4", TriggeredAtUnix: 1764460800},
		AssignedSlots:    map[int]map[string]int{1: {"claim-uid-1/part/gpu-1-cpx-nps4-0/": 1}},
	}
}

func TestReadWriteCheckpointRoundtrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), DriverPluginCheckpointFile)
	decoder, encoder := checkpointSerializer()

	checkpoint, err := readCheckpoint(path, decoder)
	require.NoError(t, err)
	assert.Equal(t, new(checkpointapi.Checkpoint), checkpoint)
	assert.Equal(t, newCheckpointState(), checkpointStateFromAPI(checkpoint))

	want := fixtureCheckpointState()
	require.NoError(t, writeCheckpoint(path, encoder, checkpointStateToAPI(want)))
	checkpoint, err = readCheckpoint(path, decoder)
	require.NoError(t, err)
	assert.Equal(t, want, checkpointStateFromAPI(checkpoint))

	require.NoError(t, writeCheckpoint(path, encoder, checkpointStateToAPI(newCheckpointState())))
	checkpoint, err = readCheckpoint(path, decoder)
	require.NoError(t, err)
	assert.Equal(t, newCheckpointState(), checkpointStateFromAPI(checkpoint))
}

func TestReadCheckpointCorrupt(t *testing.T) {
	path := filepath.Join(t.TempDir(), DriverPluginCheckpointFile)
	require.NoError(t, os.WriteFile(path, []byte(`{"apiVersion":"checkpoint.internal.amd.project-hami.io/v1","kind":"Checkpoint","preparedClaims":`), 0o600))
	decoder, _ := checkpointSerializer()
	_, err := readCheckpoint(path, decoder)
	assert.Error(t, err)
}

func TestMigrateLegacyCheckpoint(t *testing.T) {
	legacy, err := os.ReadFile("testdata/legacy-checkpoint.json")
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), DriverPluginCheckpointFile)
	require.NoError(t, os.WriteFile(path, legacy, 0o600))
	decoder, encoder := checkpointSerializer()

	require.NoError(t, migrateLegacyCheckpoint(path, encoder))
	migrated, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(migrated), `"apiVersion": "checkpoint.internal.amd.project-hami.io/v1"`)
	assert.Contains(t, string(migrated), `"kind": "Checkpoint"`)
	assert.NotContains(t, string(migrated), `"checksum"`)
	checkpoint, err := readCheckpoint(path, decoder)
	require.NoError(t, err)
	assert.Equal(t, fixtureCheckpointState(), checkpointStateFromAPI(checkpoint))

	// Second run: the file is in the new format and is left untouched.
	require.NoError(t, migrateLegacyCheckpoint(path, encoder))
	again, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, migrated, again)
	checkpoint, err = readCheckpoint(path, decoder)
	require.NoError(t, err)
	assert.Equal(t, fixtureCheckpointState(), checkpointStateFromAPI(checkpoint))
}

func TestMigrateLegacyCheckpointBadChecksum(t *testing.T) {
	legacy, err := os.ReadFile("testdata/legacy-checkpoint.json")
	require.NoError(t, err)
	tampered := []byte(strings.Replace(string(legacy), `"activeMemoryMode":"nps4"`, `"activeMemoryMode":"nps1"`, 1))
	require.NotEqual(t, legacy, tampered)
	path := filepath.Join(t.TempDir(), DriverPluginCheckpointFile)
	require.NoError(t, os.WriteFile(path, tampered, 0o600))
	_, encoder := checkpointSerializer()

	assert.Error(t, migrateLegacyCheckpoint(path, encoder))
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, tampered, after, "a corrupt legacy checkpoint must not be overwritten")
}

func TestMigrateLegacyCheckpointMissingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), DriverPluginCheckpointFile)
	_, encoder := checkpointSerializer()
	require.NoError(t, migrateLegacyCheckpoint(path, encoder))
	_, err := os.Stat(path)
	assert.True(t, os.IsNotExist(err))
}
