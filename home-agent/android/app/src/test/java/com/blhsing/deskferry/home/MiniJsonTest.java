package com.blhsing.deskferry.home;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.fail;

import java.io.IOException;
import java.util.Arrays;
import java.util.List;
import java.util.Map;
import org.junit.Test;

public class MiniJsonTest {
    @Test
    public void parsesValues() throws IOException {
        Map<String, Object> value = MiniJson.parseObject(
                " {\"s\":\"a\\\"b\\\\c\\n\\u00e9\\ud83d\\ude00/\",\"n\":-12,\"big\":4294967295,\"f\":1.5,\"e\":1e3,"
                        + "\"t\":true,\"no\":false,\"z\":null,\"a\":[1,\"x\",[],{}],\"o\":{\"k\":\"v\"}} ");
        assertEquals("a\"b\\c\né😀/", MiniJson.string(value, "s", null));
        assertEquals(-12, MiniJson.number(value, "n", 0));
        assertEquals(4294967295L, MiniJson.number(value, "big", 0));
        assertEquals(7, MiniJson.number(value, "f", 7)); // not a whole number
        assertEquals(1000, MiniJson.number(value, "e", 0));
        assertEquals(true, MiniJson.bool(value, "t", false));
        assertEquals(false, MiniJson.bool(value, "no", true));
        assertNull(value.get("z"));
        assertEquals(4, MiniJson.array(value, "a").size());
        assertEquals("v", MiniJson.string(MiniJson.object(value, "o"), "k", null));
        assertEquals("fallback", MiniJson.string(value, "missing", "fallback"));
        assertEquals("fallback", MiniJson.string(value, "n", "fallback"));
    }

    @Test
    public void rejectsMalformedJson() {
        for (String bad : new String[]{"", "{", "{\"a\":}", "{\"a\":1,}", "[1 2]", "\"unterminated", "{\"a\":1} x",
                "{a:1}", "\"\\x\"", "\"\\u12\"", "tru", "{\"a\":\"line\nbreak\"}", "[1]"}) {
            try {
                MiniJson.parseObject(bad);
                fail("accepted " + bad);
            } catch (IOException expected) {
                // Rejected.
            }
        }
    }

    @Test
    public void writesAndRoundTrips() throws IOException {
        Map<String, Object> object = MiniJson.newObject();
        object.put("type", "sync");
        object.put("enable", false);
        object.put("id", 7L);
        object.put("text", "q\"\\\n\t\u0001é");
        object.put("list", Arrays.asList(1L, "two", null));
        String json = MiniJson.write(object);
        assertEquals("{\"type\":\"sync\",\"enable\":false,\"id\":7,\"text\":\"q\\\"\\\\\\n\\t\\u0001é\",\"list\":[1,\"two\",null]}", json);
        Map<String, Object> back = MiniJson.parseObject(json);
        assertEquals("q\"\\\n\t\u0001é", MiniJson.string(back, "text", null));
        assertEquals(Arrays.asList(1L, "two", null), (List<?>) back.get("list"));
    }
}
