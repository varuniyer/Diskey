package main

import "testing"

func TestClientsReadAHeldSnapshot(t *testing.T) {
	forEachClientFixture(t, func(t *testing.T, fixture clientFixture) {
		reader, writer := fixture.one, fixture.loginAs("one", "the password of one")
		before := putEach(t, writer, []byte("old"), "a", "b")
		expectEqual(t, must(reader.HoldSnapshot())(t), before[1].Version)
		putEach(t, writer, []byte("new"), "a", "c")
		must(writer.Delete([]byte("b")))(t)
		expectEntries(t, drain(t, reader, scanCall{}), before)
		expectEqual(t, must(reader.Count(nil))(t), uint64(2))
		expectEqual(t, must(reader.Sequence())(t), before[1].Version)
		if err := reader.ReleaseSnapshot(); err != nil {
			t.Fatal(err)
		}
		expectKeys(t, drain(t, reader, scanCall{}), "a", "c")
	})
}
