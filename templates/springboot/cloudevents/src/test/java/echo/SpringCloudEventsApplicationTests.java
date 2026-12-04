package echo;

import static org.springframework.cloud.function.cloudevent.CloudEventMessageUtils.ID;
import static org.springframework.cloud.function.cloudevent.CloudEventMessageUtils.SOURCE;
import static org.springframework.cloud.function.cloudevent.CloudEventMessageUtils.SPECVERSION;
import static org.springframework.cloud.function.cloudevent.CloudEventMessageUtils.SUBJECT;
import static org.springframework.cloud.function.cloudevent.CloudEventMessageUtils.TYPE;

import java.util.UUID;
import org.junit.jupiter.api.Test;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.boot.test.context.SpringBootTest;
import org.springframework.boot.test.context.SpringBootTest.WebEnvironment;
import org.springframework.boot.webtestclient.autoconfigure.AutoConfigureWebTestClient;
import org.springframework.http.HttpHeaders;
import org.springframework.http.MediaType;
import org.springframework.test.web.reactive.server.WebTestClient;

@SpringBootTest(classes = SpringCloudEventsApplication.class,
    webEnvironment = WebEnvironment.RANDOM_PORT)
@AutoConfigureWebTestClient
public class SpringCloudEventsApplicationTests {

  @Autowired
  private WebTestClient client;

  @Test
  public void testEchoInput() {
    client.post().uri("/echo")
        .contentType(MediaType.APPLICATION_JSON)
        .headers(SpringCloudEventsApplicationTests::ceHeaders)
        .bodyValue("hello")
        .exchange()
        .expectStatus().isOk()
        .expectBody(String.class).isEqualTo("{\"message\":\"OK\"}");
  }

  @Test
  public void testEchoRoutingBasedOnType() {
    client.post().uri("/")
        .contentType(MediaType.APPLICATION_JSON)
        .headers(SpringCloudEventsApplicationTests::ceHeaders)
        .bodyValue("hello")
        .exchange()
        .expectStatus().isOk()
        .expectBody(String.class).isEqualTo("{\"message\":\"OK\"}");
  }

  private static void ceHeaders(HttpHeaders headers) {
    headers.add(SPECVERSION, "1.0");
    headers.add(ID, UUID.randomUUID().toString());
    headers.add(TYPE, "echo");
    headers.add(SOURCE, "http://localhost:8080/echo");
    headers.add(SUBJECT, "Echo content");
  }
}
