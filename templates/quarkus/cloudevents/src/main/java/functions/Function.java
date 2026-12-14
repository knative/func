package functions;

import java.nio.charset.StandardCharsets;

import io.quarkus.funqy.Funq;
import io.quarkus.funqy.knative.events.CloudEvent;
import io.quarkus.funqy.knative.events.CloudEventBuilder;

/**
 * Your Function class
 */
public class Function {

    /**
     * Use the Quarkus Funq extension for the function. This example
     * function returns "OK" as the response data.
     *
     * The event's data arrives as raw bytes, whatever its content type:
     * a plain Kafka record, for example, arrives as application/octet-stream.
     * To bind JSON data to a class instead, declare CloudEvent&lt;YourClass&gt;;
     * Funqy binds it only when the event's data content type is
     * application/json.
     *
     * @param input a CloudEvent
     * @return a CloudEvent
     */
    @Funq
    public CloudEvent<Output> function(CloudEvent<byte[]> input) {

        // Add your business logic here

        String data = input.data() == null ? "" : new String(input.data(), StandardCharsets.UTF_8);
        System.out.println(input.type() + " from " + input.source() + ": " + data);
        Output output = new Output("OK");
        return CloudEventBuilder.create().build(output);
    }

}
