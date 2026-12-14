package functions;

import java.nio.charset.StandardCharsets;

import io.quarkus.funqy.Funq;
import io.quarkus.funqy.knative.events.CloudEvent;
import io.quarkus.funqy.knative.events.CloudEventBuilder;
import tools.jackson.core.JacksonException;
import tools.jackson.databind.ObjectMapper;

/**
 * Your Function class
 */
public class Function {

    private static final ObjectMapper MAPPER = new ObjectMapper();

    /**
     * Use the Quarkus Funq extension for the function. This example
     * function returns "OK" as the response data.
     *
     * The event's data arrives as raw bytes, so the function accepts any
     * content type: a plain Kafka record, for example, arrives as
     * application/octet-stream, even when it holds JSON. The function reads
     * JSON data into an Input itself. Declaring CloudEvent&lt;Input&gt;
     * instead would make Funqy reject any event whose content type is not
     * application/json.
     *
     * @param input a CloudEvent
     * @return a CloudEvent
     */
    @Funq
    public CloudEvent<Output> function(CloudEvent<byte[]> input) {

        // Add your business logic here

        byte[] data = dataOf(input);
        try {
            Input in = MAPPER.readValue(data, Input.class);
            System.out.println(input.type() + " from " + input.source() + ": " + in);
        } catch (JacksonException e) {
            // Not an Input in JSON: use the raw bytes
            System.out.println(input.type() + " from " + input.source() + ": "
                    + new String(data, StandardCharsets.UTF_8));
        }
        Output output = new Output("OK");
        return CloudEventBuilder.create().build(output);
    }

    /**
     * Returns the event's data, or no bytes when it has none. Funqy throws a
     * NullPointerException instead of returning null for an event without a
     * body, such as a Kafka record with an empty value (a tombstone):
     * https://github.com/quarkusio/quarkus/issues/59395
     */
    private static byte[] dataOf(CloudEvent<byte[]> event) {
        try {
            byte[] data = event.data();
            return data == null ? new byte[0] : data;
        } catch (NullPointerException e) {
            return new byte[0];
        }
    }

}
